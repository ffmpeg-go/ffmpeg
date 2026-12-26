// Metadata of MP4 and QuickTime files
// Copyright (c) 2001 Fabrice Bellard
// Copyright (c) 2009 Baptiste Coudurier <baptiste.coudurier@gmail.com>
//
// This file is part of ffmpeg-go.
//
// ffmpeg-go is free software; you can redistribute it and/or
// modify it under the terms of the GNU Lesser General Public
// License as published by the Free Software Foundation; either
// version 2.1 of the License, or (at your option) any later version.
//
// ffmpeg-go is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the GNU
// Lesser General Public License for more details.

// Ported to Go from libavformat/mov.c in FFmpeg 9.1.

package mov

import (
	"encoding/binary"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"

	"golang.org/x/text/encoding/charmap"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat/id3"
	"github.com/avsuite-go/ffmpeg/avformat/isom"
	"github.com/avsuite-go/ffmpeg/avformat/mp3"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// textForm tells how an atom stores the value of a tag.
type textForm int

const (
	formText   textForm = iota // A text. A header with its length and its language can be before it.
	formRaw                    // A text without a header.
	formByte                   // A number with 1 byte.
	formLast                   // A number with 4 bytes, of which only the last one is important.
	formOfAll                  // A number, and the number of all such parts, such as "track 3 of 12".
	formGenre                  // The number of a genre in an ID3v1 tag.
	formPlace                  // A position on the earth.
	formMoment                 // A list of times in a video of a GoPro camera.
)

// textAtom describes an atom that contains a tag.
type textAtom struct {
	name string // The general name.
	form textForm
}

// textAtoms lists the atoms with tags.
var textAtoms = map[string]textAtom{
	"@PRM": {"premiere_version", formRaw}, "@PRQ": {"quicktime_version", formRaw}, "FIRM": {"firmware", formRaw},
	"aART": {"album_artist", formText}, "apID": {"account_id", formText}, "catg": {"category", formText},
	"cprt": {"copyright", formText}, "desc": {"description", formText}, "keyw": {"keywords", formText},
	"ldes": {"synopsis", formText}, "manu": {"make", formText}, "modl": {"model", formText}, "name": {"name", formText},
	"purd": {"purchase_date", formText}, "soaa": {"sort_album_artist", formText}, "soal": {"sort_album", formText},
	"soar": {"sort_artist", formText}, "soco": {"sort_composer", formText}, "sonm": {"sort_name", formText},
	"sosn": {"sort_show", formText}, "tven": {"episode_id", formText}, "tvnn": {"network", formText},
	"tvsh": {"show", formText},
	"akID": {"account_type", formByte}, "cpil": {"compilation", formByte}, "egid": {"episode_uid", formByte},
	"hdvd": {"hd_video", formByte}, "pcst": {"podcast", formByte}, "pgap": {"gapless_playback", formByte},
	"rtng": {"rating", formByte}, "stik": {"media_type", formByte},
	"tves": {"episode_sort", formLast}, "tvsn": {"season_number", formLast},
	"disk": {"disc", formOfAll}, "trkn": {"track", formOfAll}, "gnre": {"genre", formGenre},
	"loci": {"location", formPlace}, "HMMT": {"", formMoment},

	"\xa9ART": {"artist", formText}, "\xa9PRD": {"producer", formText}, "\xa9alb": {"album", formText},
	"\xa9aut": {"artist", formText}, "\xa9chp": {"chapter", formText}, "\xa9cmt": {"comment", formText},
	"\xa9com": {"composer", formText}, "\xa9cpy": {"copyright", formText}, "\xa9day": {"date", formText},
	"\xa9dir": {"director", formText}, "\xa9dis": {"disclaimer", formText}, "\xa9ed1": {"edit_date", formText},
	"\xa9enc": {"encoder", formText}, "\xa9fmt": {"original_format", formText}, "\xa9gen": {"genre", formText},
	"\xa9grp": {"grouping", formText}, "\xa9hst": {"host_computer", formText}, "\xa9inf": {"comment", formText},
	"\xa9lyr": {"lyrics", formText}, "\xa9mak": {"make", formText}, "\xa9mod": {"model", formText},
	"\xa9nam": {"title", formText}, "\xa9ope": {"original_artist", formText}, "\xa9prd": {"producer", formText},
	"\xa9prf": {"performers", formText}, "\xa9req": {"playback_requirements", formText},
	"\xa9src": {"original_source", formText}, "\xa9st3": {"subtitle", formText}, "\xa9swr": {"encoder", formText},
	"\xa9too": {"encoder", formText}, "\xa9trk": {"track", formText}, "\xa9url": {"URL", formText},
	"\xa9wrn": {"warning", formText}, "\xa9wrt": {"composer", formText}, "\xa9xyz": {"location", formText},
}

// These are the types of the data in a tag of iTunes. The value zero tells that the type is not known.
const (
	dataUTF8     = 1
	dataMac      = 3
	dataSortUTF8 = 4
	dataSigned   = 21
	dataUnsigned = 22
	dataFloat    = 23
)

// readText reads an atom with a tag, such as the title.
//
// Parameters:
//   - a: the atom.
func (d *demuxer) readText(a atom) error {
	info := textAtoms[a.kind]
	switch info.form {
	case formPlace:
		return d.readPlace(a.size)
	case formMoment:
		return d.readMoments(a.size)
	}
	if a.kind == "XMP_" && d.options.exportXMP {
		info = textAtom{"xmp", formRaw}
	}

	// A tag of iTunes can have several values.
	for {
		more, err := d.readValue(&a, &info)
		if err != nil || !more {
			return err
		}
	}
}

// readValue reads one value of a tag. The first result is true if one more value can follow.
//
// Parameters:
//   - a: the atom. The function subtracts the number of bytes that it used from the size.
//   - info: the description of the atom. The function sets the name if a table in the file gives it.
func (d *demuxer) readValue(a *atom, info *textAtom) (more bool, err error) {
	r, size := d.r, a.size
	var kind uint32
	var languageCode uint16
	language := ""
	switch {
	case d.itunes && a.size > 8:
		length, tag := int64(int32(r.Big32())), r.Tag()
		if tag != "data" || length > a.size || length < 16 {
			return false, nil
		}
		kind = r.Big32()
		r.Skip(4)
		size = length - 16
		a.size -= 16
		if info.name == "" && d.keyed && len(d.keys) != 0 {
			index := binary.BigEndian.Uint32([]byte(a.kind))
			if index > 0 && int64(index) < int64(len(d.keys)) {
				info.name = d.keys[index]
			} else if a.kind != "covr" {
				d.warn("The index of 'data' is out of range: %d < 1 or >= %d.", index, len(d.keys))
			}
		}
		if a.kind == "covr" || info.name == "com.apple.quicktime.artwork" {
			err := d.readCover(kind, size)
			a.size -= size
			return a.size > 8, err
		}
	case a.size > 4 && (info.name != "" || d.options.exportAll) && !d.itunes && info.form != formRaw:
		size = int64(r.Big16())
		if size > a.size { // The atom has no header.
			info.form = formRaw
			r.Skip(-2)
			d.warn("UDTA parsing failed retrying raw")
			return true, nil
		}
		languageCode = r.Big16()
		language = isom.Language(languageCode)
		a.size -= 4
	}

	if d.options.exportAll && info.name == "" {
		info.name = kindName(a.kind)
	}
	if info.name == "" {
		return false, nil
	}
	if a.size < 0 || size >= math.MaxInt32/2 {
		return false, damaged("the size of the tag %s is not correct", info.name)
	}

	metadata := &d.in.Metadata
	text, known := "", true
	switch {
	case info.form == formText || info.form == formRaw:
		if d.present >= 0 {
			metadata = &d.tracks[d.present].stream.Metadata
		}
		isMac := info.form != formRaw && (kind == dataMac || kind == 0 && (languageCode < 0x400 || languageCode == 0x7FFF))
		if text, known, err = d.decodeText(kind, isMac, size); err != nil {
			return false, err
		}
		if !known {
			d.warn("Skipping unhandled metadata %s of type %d", info.name, kind)
			return false, nil
		}
	default:
		if text = d.readNumber(info.form, size); text == "" {
			break
		}
		metadata.Set(info.name, text)
		a.size -= size
		return d.itunes && a.size > 8, nil
	}

	if old, found := metadata.Get(info.name); found && d.itunes {
		metadata.Set(info.name, old+";"+text)
	} else {
		metadata.Set(info.name, text)
	}
	if language != "" && language != "und" {
		metadata.Set(info.name+"-"+language, text)
	}
	if info.name == "encoder" {
		var major, minor, micro int
		if n, _ := fmt.Sscanf(text, "HandBrake %d.%d.%d", &major, &minor, &micro); n == 3 {
			d.handBrake = 1000000*major + 1000*minor + micro
		}
	}
	a.size -= size
	return d.itunes && a.size > 8, nil
}

// decodeText reads a value as text. The second result is false if the program does not know the type.
//
// Parameters:
//   - kind: the type of the data.
//   - isMac: true if the text has the character set of the Macintosh.
//   - size: the number of bytes.
func (d *demuxer) decodeText(kind uint32, isMac bool, size int64) (text string, known bool, err error) {
	if !isMac && kind >= dataSigned && kind <= dataUnsigned {
		var v uint32
		if size <= 4 {
			for range size {
				v = v<<8 | uint32(d.r.Byte())
			}
			if kind == dataSigned && size > 0 {
				shift := 32 - 8*size
				return strconv.Itoa(int(int32(v<<shift) >> shift)), true, nil
			}
		}
		return strconv.Itoa(int(v)), true, nil
	}
	if !isMac && kind == dataFloat && size >= 4 {
		return fmt.Sprintf("%f", math.Float32frombits(d.r.Big32())), true, nil
	}
	if !isMac && kind > dataUTF8 && kind != dataSortUTF8 {
		return "", false, nil
	}
	data, err := d.bytes(size)
	if err != nil {
		return "", false, err
	}
	if isMac {
		return macText(data), true, nil
	}
	return cString(data), true, nil
}

// macText converts a text with the character set of the Macintosh.
//
// Parameters:
//   - data: the text.
func macText(data []byte) string {
	var text strings.Builder
	for _, c := range []byte(cString(data)) {
		text.WriteRune(charmap.Macintosh.DecodeByte(c))
	}
	return text.String()
}

// readNumber reads a value that is a number. The result is empty if the number is not correct.
//
// Parameters:
//   - form: the form of the number.
//   - size: the number of bytes.
func (d *demuxer) readNumber(form textForm, size int64) string {
	r := d.r
	switch form {
	case formLast:
		r.Skip(3)
		fallthrough
	case formByte:
		return strconv.Itoa(int(r.Byte()))
	case formOfAll:
		r.Skip(2)
		number, all := int16(r.Big16()), int16(0)
		if size >= 6 {
			all = int16(r.Big16())
		}
		if all == 0 {
			return strconv.Itoa(int(number))
		}
		return fmt.Sprintf("%d/%d", number, all)
	case formGenre:
		r.Skip(1)
		return id3.Genre(int(r.Byte()) - 1)
	}
	return ""
}

// readCover reads a picture.
//
// Parameters:
//   - kind: the format of the picture.
//   - size: the number of bytes.
func (d *demuxer) readCover(kind uint32, size int64) error {
	var id avcodec.ID
	switch kind {
	case 13:
		id = avcodec.MJPEG
	case 14:
		id = avcodec.PNG
	case 27:
		id = "bmp"
	default:
		d.warn("Unknown cover type: 0x%x.", kind)
		d.r.Skip(size)
		return nil
	}
	position := d.r.Tell()
	picture, err := d.bytes(size)
	if err != nil {
		return damaged("Error parsing cover art: %w", err)
	}
	// The format in the file is frequently not correct.
	if len(picture) >= 8 && id != "bmp" {
		id = avcodec.MJPEG
		if string(picture[:8]) == "\x89PNG\r\n\x1a\n" {
			id = avcodec.PNG
		}
	}
	d.newTrack(d.in.AddPicture(id, picture)).stream.Picture.Position = position
	return nil
}

// readPlace reads a position on the earth.
//
// Parameters:
//   - size: the number of bytes.
func (d *demuxer) readPlace(size int64) error {
	if size < 20 {
		return damaged("loci too short")
	}
	r := d.r
	r.Skip(4)
	language := isom.Language(r.Big16())
	size -= 6
	var place []byte
	for terminated := false; !terminated && size > 0 && !r.EOF(); size-- {
		c := r.Byte()
		if terminated = c == 0; !terminated && len(place) < 99 {
			place = append(place, c)
		}
	}
	if size < 1 {
		return damaged("place name too long")
	}
	r.Skip(1) // The role of the place.
	if size--; size < 12 {
		return damaged("loci too short (%d bytes left, need at least 12)", size)
	}
	var position [3]float64
	for i := range position {
		position[i] = float64(float32(int32(r.Big32())) / 65536)
	}
	text := fmt.Sprintf("%+08.4f%+09.4f", position[1], position[0])
	if position[2] != 0 {
		text += fmt.Sprintf("%+f", position[2])
	}
	text += "/" + string(place)
	if language != "" && language != "und" {
		d.in.Metadata.Set("location-"+language, text)
	}
	d.in.Metadata.Set("location", text)
	return nil
}

// readMoments reads the times that the user of a camera marked. They become chapters.
//
// Parameters:
//   - size: the number of bytes.
func (d *demuxer) readMoments(size int64) error {
	if size < 2 || d.options.ignoreChapters {
		return nil
	}
	count := int64(d.r.Big32())
	if count > size/4 {
		return damaged("the number of moments is not correct")
	}
	for i := int64(0); i < count && !d.r.EOF(); i++ {
		start := int64(int32(d.r.Big32()))
		d.in.AddChapter(i, avutil.Rational{Num: 1, Den: 1000}, start, avutil.NoTimestamp, "")
	}
	if d.r.EOF() {
		return io.ErrUnexpectedEOF
	}
	return nil
}

// readItemList reads the metadata of iTunes.
//
// Parameters:
//   - a: the atom.
func (d *demuxer) readItemList(a atom) error {
	d.itunes = true
	defer func() { d.itunes = false }()
	return d.readAtoms(a)
}

// readKeys reads the names of the tags. The atoms with the values refer to them by a number.
//
// Parameters:
//   - a: the atom.
func (d *demuxer) readKeys(a atom) error {
	if a.size < 8 {
		return nil
	}
	r := d.r
	r.Skip(4)
	count, left := int64(r.Big32()), a.size-8
	if count > left/8 {
		return damaged("The 'keys' atom with the invalid key count: %d", count)
	}
	d.keys = make([]string, 1, count+1) // The numbers start at 1.
	for i := range count {
		size, kind := int64(r.Big32()), r.Tag()
		if size < 8 || size > left {
			return damaged("The key# %d in meta has invalid size:%d", i+1, size)
		}
		left -= size
		if kind != "mdta" {
			r.Skip(size - 8)
			d.keys = append(d.keys, "")
			continue
		}
		key, err := d.bytes(size - 8)
		if err != nil {
			return err
		}
		d.keys = append(d.keys, cString(key))
	}
	return nil
}

// readMeta reads a container for metadata. QuickTime files do not have a version at its start, but MP4 files have it.
//
// Parameters:
//   - a: the atom.
func (d *demuxer) readMeta(a atom) error {
	for ; a.size > 8; a.size -= 4 {
		if d.r.EOF() {
			return io.ErrUnexpectedEOF
		}
		if d.r.Tag() == "hdlr" {
			d.r.Skip(-8)
			a.size += 4
			return d.readAtoms(a)
		}
	}
	return nil
}

// readCustom reads a tag of iTunes that contains its name.
//
// Parameters:
//   - a: the atom.
func (d *demuxer) readCustom(a atom) error {
	t := d.last()
	if t == nil {
		return nil
	}
	r := d.r
	end := r.Tell() + a.size
	defer func() { r.SeekTo(end) }()

	parts := map[string]string{}
	for range 3 {
		if end-r.Tell() <= 12 {
			break
		}
		size, kind := int64(r.Big32()), r.Tag()
		r.Skip(4)
		if size < 12 || size-12 > end-r.Tell() {
			break
		}
		size -= 12
		if kind == "data" && size > 4 {
			r.Skip(4)
			size -= 4
		} else if kind != "mean" && kind != "name" {
			break
		}
		if _, found := parts[kind]; found {
			break
		}
		text, err := d.bytes(size)
		if err != nil {
			return err
		}
		parts[kind] = cString(text)
	}
	mean, hasMean := parts["mean"]
	key, hasKey := parts["name"]
	value, hasValue := parts["data"]
	if !hasMean || !hasKey || !hasValue {
		return nil
	}

	if key == "iTunSMPB" {
		t.setGaps(value)
	}
	if mean == "com.apple.iTunes" && key == "DISCSUBTITLE" {
		d.in.Metadata.Set("disc_subtitle", value)
	}
	if key != "cdec" {
		d.in.Metadata.Set(key, value)
	}
	return nil
}

// setGaps sets the samples that are not a part of the audio.
//
// Parameters:
//   - text: the tag of iTunes with their number.
func (t *track) setGaps(text string) {
	start, end, samples, ok := mp3.ParseITunesGaps(text)
	s := t.stream
	if !ok || s.SampleRate <= 0 || s.TimeBase.Num == 0 {
		return
	}
	// inSamples converts a time of the stream to a number of samples.
	inSamples := func(time int64) int64 {
		return avutil.RescaleTime(time, s.TimeBase, avutil.Rational{Num: 1, Den: s.SampleRate})
	}
	if start > 0 && start < 16384 {
		s.InitialPadding = int(inSamples(start))
	}
	if end > 0 {
		duration := inSamples(s.Duration)
		end, samples = inSamples(end), inSamples(samples)
		if duration > end && duration > samples {
			s.TrimSamples(0, duration-end, duration)
		}
	}
}

// readKind reads how a player must use a track.
//
// Parameters:
//   - a: the atom.
func (d *demuxer) readKind(a atom) error {
	if a.size < 6 {
		return damaged("the kind box is too short")
	}
	t := d.last()
	if t == nil {
		return nil
	}
	if version, flags := d.readVersion(); version != 0 || flags != 0 {
		return damaged("Unsupported 'kind' box with version %d, flags: %x", version, flags)
	}
	data, err := d.bytes(a.size - 4)
	if err != nil {
		return err
	}
	parts := strings.SplitN(string(data), "\x00", 3)
	if len(parts) < 3 {
		return damaged("the kind box has no end of a text")
	}
	t.stream.Disposition |= isom.DispositionFor(parts[0], parts[1])
	return nil
}

// readChapterList reads the chapters in the format of Nero.
//
// Parameters:
//   - a: the atom.
func (d *demuxer) readChapterList(a atom) error {
	left := a.size - 5
	if d.options.ignoreChapters || left < 0 {
		return nil
	}
	version, _ := d.readVersion()
	if version != 0 {
		d.r.Skip(4)
	}
	for i := range int64(d.r.Byte()) {
		if left < 9 {
			return nil
		}
		start, size := int64(d.r.Big64()), int64(d.r.Byte())
		if left -= 9 + size; left < 0 {
			return nil
		}
		title, err := d.bytes(size)
		if err != nil {
			return err
		}
		d.in.AddChapter(i, avutil.Rational{Num: 1, Den: 10000000}, start, avutil.NoTimestamp, cString(title))
	}
	return nil
}

// readChapterTracks reads the numbers of the tracks that contain chapters.
//
// Parameters:
//   - a: the atom.
func (d *demuxer) readChapterTracks(a atom) error {
	d.chapterTracks = nil
	for i := int64(0); i < a.size/4 && !d.r.EOF(); i++ {
		d.chapterTracks = append(d.chapterTracks, d.r.Big32())
	}
	return nil
}

// These are the identifiers of the atoms with the name uuid.
const (
	uuidManifest  = "\xa5\xd4\x0b\x30\xe8\x14\x11\xdd\xba\x2f\x08\x00\x20\x0c\x9a\x66"
	uuidXMP       = "\xbe\x7a\xcf\xcb\x97\xa9\x42\xe8\x9c\x71\x99\x94\x91\xe3\xaf\xac"
	uuidSpherical = "\xff\xcc\x82\x63\xf8\x55\x4a\x93\x88\x14\x58\x7a\x02\x52\x1f\xdd"
)

// readUUID reads an atom whose name is a long number.
//
// Parameters:
//   - a: the atom.
func (d *demuxer) readUUID(a atom) error {
	if a.size < 16 || a.size >= math.MaxInt32 {
		return damaged("the size of an uuid atom is not correct")
	}
	t := d.last()
	if t == nil {
		return nil
	}
	identifier, err := d.bytes(16)
	if err != nil {
		return err
	}
	size := a.size - 16
	switch string(identifier) {
	case uuidManifest:
		if size < 4 {
			return damaged("the manifest is too short")
		}
		d.r.Skip(4)
		data, err := d.bytes(size - 4)
		if err != nil {
			return err
		}
		d.readManifest(cString(data))
	case uuidXMP:
		if !d.options.exportXMP {
			break
		}
		data, err := d.bytes(size)
		if err != nil {
			return err
		}
		d.in.Metadata.Set("xmp", cString(data))
	case uuidSpherical:
		data, err := d.bytes(size)
		if err != nil {
			return err
		}
		if t.readSphericalText(cString(data)); t.spherical == nil {
			d.warn("Invalid spherical metadata found")
		}
	}
	return nil
}

// readManifest reads the bit rates of the streams from the manifest of a live presentation.
//
// Parameters:
//   - text: the manifest.
func (d *demuxer) readManifest(text string) {
	const name = `systembitrate="`
	for lower := strings.ToLower(text); ; {
		at := strings.Index(lower, name)
		if at < 0 {
			return
		}
		lower = lower[at+len(name):]
		number, _, complete := strings.Cut(lower, `"`)
		rate, err := strconv.ParseInt(strings.TrimSpace(number), 10, 64)
		if err != nil || !complete || rate < 0 {
			rate = 0
		}
		d.bitRates = append(d.bitRates, rate)
	}
}

// addStreamBitRates gives the bit rates from a manifest to the streams.
func (d *demuxer) addStreamBitRates() {
	for i, rate := range d.bitRates {
		if i < len(d.in.Streams) {
			d.in.Streams[i].BitRate = rate
		}
	}
}
