// The atoms of MP4 and QuickTime files that describe the file and its tracks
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
	"bytes"
	"compress/zlib"
	"io"
	"math"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/ffmpeg-go/ffmpeg/avcodec"
	"github.com/ffmpeg-go/ffmpeg/avformat"
	"github.com/ffmpeg-go/ffmpeg/avformat/isom"
	"github.com/ffmpeg-go/ffmpeg/avutil"
)

// readFileType reads the brands, which tell for which programs the file is.
//
// Parameters:
//   - a: the atom.
func (d *demuxer) readFileType(a atom) error {
	brand, err := d.bytes(4)
	if err != nil {
		return err
	}
	if len(d.tracks) != 0 {
		if d.in.Strict >= avutil.ComplianceStrict {
			return damaged("the file has two file types")
		}
		return nil
	}
	d.iso = string(brand) != "qt  "
	metadata := &d.in.Metadata
	metadata.Set("major_brand", cString(brand))
	metadata.Set("minor_version", strconv.Itoa(int(d.r.Big32())))
	compatible, err := d.bytes(a.size - 8)
	if err != nil {
		return err
	}
	metadata.Set("compatible_brands", cString(compatible))
	d.quickTime = bytes.Contains(compatible, []byte("qt  "))
	if string(brand) == "aaxc" {
		d.setAudibleKey()
	}
	return nil
}

// cString returns the text before the first zero byte.
//
// Parameters:
//   - text: the bytes.
func cString(text []byte) string {
	before, _, _ := bytes.Cut(text, []byte{0})
	return string(before)
}

// readMovie reads the description of the file.
//
// Parameters:
//   - a: the atom.
func (d *demuxer) readMovie(a atom) error {
	if d.foundMovie {
		d.warn("Found duplicated MOOV Atom. Skipped it")
		d.r.Skip(a.size)
		return nil
	}
	if err := d.readAtoms(a); err != nil {
		return err
	}
	d.foundMovie = true
	return nil
}

// readCompressedMovie reads a description of the file that is compressed.
//
// Parameters:
//   - a: the atom.
func (d *demuxer) readCompressedMovie(a atom) error {
	r := d.r
	r.Skip(4)
	if r.Tag() != "dcom" {
		return damaged("the compressed header has no method")
	}
	if r.Tag() != "zlib" {
		return damaged("unknown compression for cmov atom !")
	}
	r.Skip(4)
	if r.Tag() != "cmvd" {
		return damaged("the compressed header has no data")
	}
	size := int64(r.Big32())
	data, err := d.bytes(a.size - 6*4)
	if err != nil {
		return err
	}
	z, err := zlib.NewReader(bytes.NewReader(data))
	if err != nil {
		return damaged("the compressed header is not correct: %w", err)
	}
	header, err := io.ReadAll(io.LimitReader(z, size+1))
	if err != nil || int64(len(header)) > size {
		return damaged("the compressed header is not correct")
	}
	d.r = avformat.NewMemoryReader(header)
	defer func() { d.r = r }()
	return d.readAtoms(atom{kind: "moov", size: int64(len(header))})
}

// readMediaData finds the start of the media data.
//
// Parameters:
//   - a: the atom.
func (d *demuxer) readMediaData(a atom) error {
	d.foundData = d.foundData || a.size != 0
	return nil
}

// readWide reads an empty atom. A program can use its space to change the size of the next atom to 64 bits.
//
// Parameters:
//   - a: the atom.
func (d *demuxer) readWide(a atom) error {
	if a.size < 8 {
		return nil
	}
	if d.r.Big32() != 0 || d.r.Tag() != "mdat" {
		return nil
	}
	return d.readMediaData(atom{"mdat", a.size - 8})
}

// readFree finds the name of a program that writes a different type of time in the index of the fragments.
//
// Parameters:
//   - a: the atom.
func (d *demuxer) readFree(a atom) error {
	if a.size < 8 {
		return nil
	}
	content, err := d.bytes(min(a.size, 16))
	if err != nil {
		return err
	}
	if !d.foundMovie && !d.foundData && string(content[:8]) == "Anevia\x1A\x1A" && d.options.accessTimes == timesAutomatic {
		d.options.accessTimes = timesPTS
	}
	return nil
}

// epoch is the number of seconds between the start of the times in the file, which is 1904, and the year 1970.
const epoch = 2082844800

// readDates reads the dates of the creation and of the last change.
//
// Parameters:
//   - metadata: the metadata that gets the date.
//   - version: the version of the atom.
func (d *demuxer) readDates(metadata *avutil.Dict, version byte) {
	var seconds int64
	if version == 1 {
		seconds = int64(d.r.Big64())
		d.r.Skip(8)
		if seconds < 0 {
			return
		}
	} else {
		seconds = int64(d.r.Big32())
		d.r.Skip(4)
		if seconds > 0 && seconds < epoch {
			d.warn("Detected creation time before 1970, parsing as unix timestamp.")
			seconds += epoch
		}
	}
	if seconds == 0 {
		return
	}
	seconds -= epoch
	if seconds*1000000/1000000 != seconds {
		return
	}
	// Go can also represent dates that C cannot represent.
	if date := time.Unix(seconds, 0); date.UTC().Year() <= math.MaxInt32 {
		metadata.Set("creation_time", avutil.FormatDate(date))
	}
}

// readDuration reads a time with 32 bits, or with 64 bits in version 1.
//
// Parameters:
//   - version: the version of the atom.
func (d *demuxer) readDuration(version byte) int64 {
	if version == 1 {
		return int64(d.r.Big64())
	}
	return int64(d.r.Big32())
}

// readVersion reads the version and the flags that are at the start of most atoms.
func (d *demuxer) readVersion() (version byte, flags uint32) {
	v := d.r.Big32()
	return byte(v >> 24), v & 0xFFFFFF
}

// readMatrix reads a change of the position of the picture.
func (d *demuxer) readMatrix() (m avcodec.DisplayMatrix) {
	for i := range m {
		m[i] = int32(d.r.Big32())
	}
	return m
}

// readMovieHeader reads the properties of the full file.
//
// Parameters:
//   - a: the atom.
func (d *demuxer) readMovieHeader(atom) error {
	version, _ := d.readVersion()
	d.readDates(&d.in.Metadata, version)
	d.timeScale = int(int32(d.r.Big32()))
	if d.timeScale <= 0 {
		d.warn("Invalid mvhd time scale %d, defaulting to 1", d.timeScale)
		d.timeScale = 1
	}
	d.duration = d.readDuration(version)
	d.r.Skip(4 + 2 + 10) // The speed, the volume and reserved bytes.
	d.matrix = d.readMatrix()
	d.r.Skip(7 * 4)
	return nil
}

// These are the flags of a track.
const trackEnabled = 1

// identity is the matrix that does not change the picture.
var identity = avcodec.DisplayMatrix{0: 1 << 16, 4: 1 << 16, 8: 1 << 30}

// readTrackHeader reads the number of a track and the position of its picture.
//
// Parameters:
//   - a: the atom.
func (d *demuxer) readTrackHeader(atom) error {
	t := d.last()
	if t == nil {
		return nil
	}
	s, r := t.stream, d.r
	if s.Code != -1 {
		return damaged("a track has two headers")
	}
	version, flags := d.readVersion()
	if flags&trackEnabled != 0 {
		s.Disposition |= avformat.DispositionDefault
	}
	d.readDuration(version) // The date of the creation.
	d.readDuration(version) // The date of the last change.
	s.Code = int(int32(r.Big32()))
	t.id = s.Code
	r.Skip(4)
	d.readDuration(version)
	r.Skip(8 + 4*2)
	own := d.readMatrix()
	width, height := int32(r.Big32()), int32(r.Big32())
	t.width, t.height = int(width>>16), int(height>>16)

	// Apply the matrix of the file after the matrix of the track.
	var m avcodec.DisplayMatrix
	for i := range 3 {
		for j := range 3 {
			for e, shift := range [3]int{16, 16, 30} {
				m[3*i+j] += int32(int64(own[3*i+e]) * int64(d.matrix[3*e+j]) >> shift)
			}
		}
	}
	if m == identity {
		return nil
	}
	t.matrix = &m

	// A matrix can also change the shape of the pixels.
	if width != 0 && height != 0 {
		x := math.Hypot(float64(m[0]), float64(m[3]))
		y := math.Hypot(float64(m[1]), float64(m[4]))
		if x > 1 && y > 1 && x < 1<<24 && y < 1<<24 && math.Abs(x/y-1) > 0.01 {
			s.Aspect = avutil.FromFloat(x/y, math.MaxInt32)
		}
	}
	return nil
}

// readMediaHeader reads the time scale and the language of a track.
//
// Parameters:
//   - a: the atom.
func (d *demuxer) readMediaHeader(atom) error {
	t := d.last()
	if t == nil {
		return nil
	}
	if t.timeScale != 0 {
		return damaged("Multiple mdhd?")
	}
	version, _ := d.readVersion()
	if version > 1 {
		return damaged("the version %d of the media header is not supported", version)
	}
	s := t.stream
	d.readDates(&s.Metadata, version)
	t.timeScale = int(int32(d.r.Big32()))
	if t.timeScale <= 0 {
		d.warn("Invalid mdhd time scale %d, defaulting to 1", t.timeScale)
		t.timeScale = 1
	}
	s.Duration = d.readDuration(version)
	if version == 1 && s.Duration == -1 || version != 1 && s.Duration == math.MaxUint32 {
		s.Duration = 0
	}
	if language := isom.Language(d.r.Big16()); language != "" {
		s.Metadata.Set("language", language)
	}
	d.r.Skip(2)
	return nil
}

// readHandler reads the type of a track or of metadata.
//
// Parameters:
//   - a: the atom.
func (d *demuxer) readHandler(a atom) error {
	r := d.r
	r.Skip(8)
	kind := r.Tag()
	if d.present < 0 { // The atom is not in a track.
		d.keyed = d.keyed || kind == "mdta"
		return nil
	}
	s := d.last().stream
	switch kind {
	case "vide":
		s.Type = avcodec.Video
	case "soun":
		s.Type = avcodec.Audio
	case "m1a ":
		s.ID = avcodec.MP2
	case "subp", "clcp":
		s.Type = avcodec.Subtitle
	}
	r.Skip(12)

	size := a.size - 24
	if size <= 0 {
		return nil
	}
	title, err := d.bytes(size)
	if err != nil {
		return err
	}
	if title[0] != 0 {
		if !d.iso && int64(title[0]) == size-1 { // QuickTime files have the length before the text.
			title = title[1:]
		}
		if _, found := s.Metadata.Get("handler_name"); !found {
			s.Metadata.Set("handler_name", cString(title))
		}
	}
	return nil
}

// readVideoHeader reads how to put the picture on a background.
//
// Parameters:
//   - a: the atom.
func (d *demuxer) readVideoHeader(atom) error {
	d.r.Skip(4)
	mode := d.r.Big16()
	t := d.last()
	if t == nil || t.stream.Type != avcodec.Video {
		return nil
	}
	alpha := avutil.AlphaUnspecified
	switch mode {
	case 0, 0x40: // Copy the pixels.
	case 0x100:
		alpha = avutil.AlphaStraight
	case 0x102:
		alpha = avutil.AlphaPremultiplied
	default:
		d.warn("Unhandled graphics mode: 0x%x", mode)
	}
	t.stream.Color.Alpha = alpha
	return nil
}

// readEditList reads which parts of the media are in the track.
//
// Parameters:
//   - a: the atom.
func (d *demuxer) readEditList(a atom) error {
	t := d.last()
	if t == nil || d.options.ignoreEdits {
		return nil
	}
	version, _ := d.readVersion()
	count := int64(int32(d.r.Big32()))
	width := int64(12)
	if version == 1 {
		width = 20
	}
	if size := a.size - 8; size != count*width {
		if d.in.Strict >= avutil.ComplianceStrict {
			return damaged("Invalid edit list entry_count: %d for elst atom of size: %d bytes.", count, a.size)
		}
		count = size / width
		if count*width != size {
			d.warn("ELST atom of %d bytes, bigger than %d entries.", size, count)
		}
	}
	if count <= 0 {
		return nil
	}
	if t.edits != nil {
		d.warn("Duplicated ELST atom")
		t.edits = nil
	}
	for i := int64(0); i < count && !d.r.EOF(); i++ {
		e := edit{duration: d.readDuration(version)}
		if e.time = d.readDuration(version); version != 1 {
			e.time = int64(int32(e.time))
		}
		e.rate = float32(d.r.Big32()) / 65536
		if e.time < -1 && d.in.Strict >= avutil.ComplianceStrict {
			return damaged("Track %d, edit %d: Invalid edit list media time=%d", t.stream.Index, i, e.time)
		}
		if e.duration < 0 {
			return damaged("Track %d, edit %d: Invalid edit list duration=%d", t.stream.Index, i, e.duration)
		}
		t.edits = append(t.edits, e)
	}
	return nil
}

// readTimecodeInfo reads the tracks that contain the timecode of a track.
//
// Parameters:
//   - a: the atom.
func (d *demuxer) readTimecodeInfo(a atom) error {
	t := d.last()
	if t == nil || a.size%4 != 0 {
		return damaged("the reference to the timecode is not correct")
	}
	for range a.size / 4 {
		if d.r.EOF() {
			return io.ErrUnexpectedEOF
		}
		t.link(a.kind, d.r.Big32())
	}
	return nil
}

// readReference reads a reference to one other track.
//
// Parameters:
//   - a: the atom.
func (d *demuxer) readReference(a atom) error {
	t := d.last()
	if t == nil {
		return nil
	}
	if a.size > 4 {
		if a.kind != "vdep" {
			return damaged("Only a single tref of type %s is supported", a.kind)
		}
		d.warn("More than one vdep reference is not supported.")
	}
	if a.size < 4 {
		return damaged("the reference to a track is not correct")
	}
	t.link(a.kind, d.r.Big32())
	return nil
}

// readDataReferences reads the names of the files that contain the samples.
//
// Parameters:
//   - a: the atom.
func (d *demuxer) readDataReferences(a atom) error {
	t := d.last()
	if t == nil {
		return nil
	}
	r := d.r
	r.Skip(4)
	count := int64(r.Big32())
	if count == 0 || count > (a.size-1)/12+1 {
		return damaged("the number of data references is not correct")
	}
	t.references = make([]dataReference, 0, count)
	for range count {
		size := int64(r.Big32())
		next := r.Tell() + size - 4
		if size < 12 {
			return damaged("the size of a data reference is not correct")
		}
		kind := r.Tag()
		r.Skip(4)
		if kind == "alis" && size > 150 {
			ref, err := d.readAlias(next)
			if err != nil {
				return err
			}
			t.references = append(t.references, ref)
		}
		r.SeekTo(next)
	}
	// The list keeps its length, although it does not contain the references that are not known.
	t.references = t.references[:count]
	return nil
}

// readAlias reads a name of a file in the format of the Macintosh.
//
// Parameters:
//   - end: the position after the alias.
func (d *demuxer) readAlias(end int64) (ref dataReference, err error) {
	r := d.r
	// name reads a text with a constant number of bytes. The length is before it.
	name := func(size int64) string {
		length := int64(r.Byte())
		text, readErr := d.bytes(size)
		if readErr != nil {
			err = readErr
			return ""
		}
		return cString(text[:min(length, size)])
	}
	r.Skip(10)
	ref.volume = name(27)
	r.Skip(12)
	ref.name = name(63)
	r.Skip(16)
	if err != nil {
		return ref, err
	}
	ref.up, ref.down = int16(r.Big16()), int16(r.Big16())
	r.Skip(16)

	for kind := int16(0); kind != -1 && r.Tell() < end; {
		if r.EOF() {
			return ref, io.ErrUnexpectedEOF
		}
		kind = int16(r.Big16())
		size := int64(r.Big16())
		size += size & 1
		switch kind {
		case 2: // The full path.
			text, err := d.bytes(size)
			if err != nil {
				return ref, err
			}
			path := string(text)
			if len(path) > len(ref.volume) {
				path = strings.TrimPrefix(path, ref.volume)
			}
			ref.path = strings.NewReplacer(":", "/", "\x00", "/").Replace(strings.TrimRight(path, "\x00"))
		case 0: // The directory.
			text, err := d.bytes(size)
			if err != nil {
				return ref, err
			}
			ref.directory = strings.ReplaceAll(cString(text), ":", "/")
		default:
			r.Skip(size)
		}
	}
	return ref, nil
}

// openReference selects the file that contains the samples of a track.
//
// Parameters:
//   - t: the track.
func (d *demuxer) openReference(t *track) {
	if t.reference < 1 || t.reference > len(t.references) || t.references[t.reference-1].path == "" {
		t.reader = d.in.Reader
		return
	}
	ref := &t.references[t.reference-1]
	message := "error opening alias"
	if d.options.externalFiles {
		if address := d.referenceAddress(ref); address != "" {
			if resource, err := avformat.OpenResource(address, false); err == nil {
				t.reader = avformat.NewReader(resource)
				d.external = append(d.external, resource)
				return
			}
		}
	} else {
		message = "Set enable_drefs to allow this. Skipped opening external track"
	}
	d.warn("%s: stream %d, alias: path='%s', dir='%s', filename='%s', volume='%s', nlvl_from=%d, nlvl_to=%d",
		message, t.stream.Index, ref.path, ref.directory, ref.name, ref.volume, ref.up, ref.down)
}

// referenceAddress returns the address of an external file, or an empty text if the program must not open the file.
//
// Parameters:
//   - ref: the reference.
func (d *demuxer) referenceAddress(ref *dataReference) string {
	if ref.down <= 0 || ref.up <= 0 {
		if !d.options.absolutePaths {
			d.warn("Absolute path %s not tried for security reasons, "+
				"set demuxer option use_absolute_path to allow absolute paths", ref.path)
			return ""
		}
		d.warn("Using absolute path on user request, this is a possible security issue")
		return ref.path
	}

	// Find the part of the path below the common directory.
	below := len(ref.path)
	for level := int16(0); level < ref.down; level++ {
		below = strings.LastIndexByte(ref.path[:below], '/')
		if below < 0 {
			if level != ref.down-1 {
				return ""
			}
			break
		}
	}
	target := ref.path[below+1:]
	source := d.in.Address
	directory := source[:strings.LastIndexByte(source, '/')+1]
	address := directory + strings.Repeat("../", int(ref.up)-1) + target
	if d.options.absolutePaths {
		return address
	}
	if source != "" && !sameOrigin(source, address) {
		d.warn("Reference with mismatching origin, %s not tried for security reasons, "+
			"set demuxer option use_absolute_path to allow it anyway", ref.path)
		return ""
	}
	// Do not permit a path that leaves the directory.
	if strings.Contains(target, "..") || strings.Contains(target, ":") || ref.up > 1 && source == "" ||
		strings.HasPrefix(address, "/") && directory == "" {
		return ""
	}
	return address
}

// sameOrigin tells if two addresses are for the same computer and the same user.
//
// Parameters:
//   - a, b: the addresses.
func sameOrigin(a, b string) bool {
	first, err1 := url.Parse(a)
	second, err2 := url.Parse(b)
	if err1 != nil || err2 != nil {
		return !strings.Contains(a, "://") && !strings.Contains(b, "://")
	}
	return first.Scheme == second.Scheme && first.Host == second.Host && first.User.String() == second.User.String()
}
