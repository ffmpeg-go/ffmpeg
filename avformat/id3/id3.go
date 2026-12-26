// Copyright (c) 2003 Fabrice Bellard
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

// Ported to Go from libavformat/id3v2.c in FFmpeg 9.1.

// Package id3 reads and writes ID3 tags, which contain the metadata of many audio files.
package id3

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"fmt"
	"io"
	"slices"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/language"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// HeaderSize is the number of bytes in the header of a tag, and in the header of a frame of versions 3 and 4.
const HeaderSize = 10

// privatePrefix is the start of the keys for the frames with private data.
const privatePrefix = "id3v2_priv."

// maxFrame is the largest size of a frame.
const maxFrame = 1 << 28

// Names gives the names of the frames that versions 3 and 4 have in common.
var Names = []avutil.TagName{
	{Native: "COMM", Generic: "comment"},
	{Native: "TALB", Generic: "album"},
	{Native: "TCOM", Generic: "composer"},
	{Native: "TCON", Generic: "genre"},
	{Native: "TCOP", Generic: "copyright"},
	{Native: "TENC", Generic: "encoded_by"},
	{Native: "TIT2", Generic: "title"},
	{Native: "TLAN", Generic: "language"},
	{Native: "TPE1", Generic: "artist"},
	{Native: "TPE2", Generic: "album_artist"},
	{Native: "TPE3", Generic: "performer"},
	{Native: "TPOS", Generic: "disc"},
	{Native: "TPUB", Generic: "publisher"},
	{Native: "TRCK", Generic: "track"},
	{Native: "TSSE", Generic: "encoder"},
	{Native: "USLT", Generic: "lyrics"},
}

// Names4 gives the names of the frames that only version 4 has.
var Names4 = []avutil.TagName{
	{Native: "TCMP", Generic: "compilation"},
	{Native: "TDRC", Generic: "date"},
	{Native: "TDRL", Generic: "date"},
	{Native: "TDEN", Generic: "creation_time"},
	{Native: "TSOA", Generic: "album-sort"},
	{Native: "TSOP", Generic: "artist-sort"},
	{Native: "TSOT", Generic: "title-sort"},
	{Native: "TSST", Generic: "disc_subtitle"},
	{Native: "TIT1", Generic: "grouping"},
}

// names2 gives the names of the frames of version 2.
var names2 = []avutil.TagName{
	{Native: "TAL", Generic: "album"},
	{Native: "TCO", Generic: "genre"},
	{Native: "TCP", Generic: "compilation"},
	{Native: "TT2", Generic: "title"},
	{Native: "TEN", Generic: "encoded_by"},
	{Native: "TP1", Generic: "artist"},
	{Native: "TP2", Generic: "album_artist"},
	{Native: "TP3", Generic: "performer"},
	{Native: "TRK", Generic: "track"},
}

// PictureTypes contains the names of the types of pictures. The position is the number in the file.
var PictureTypes = [21]string{
	"Other", "32x32 pixels 'file icon'", "Other file icon", "Cover (front)", "Cover (back)", "Leaflet page",
	"Media (e.g. label side of CD)", "Lead artist/lead performer/soloist", "Artist/performer", "Conductor",
	"Band/Orchestra", "Composer", "Lyricist/text writer", "Recording Location", "During recording",
	"During performance", "Movie/video screen capture", "A bright coloured fish", "Illustration",
	"Band/artist logotype", "Publisher/Studio logotype",
}

// These types are in [PictureTypes] only one time in a file.
const (
	FileIcon      = 1
	OtherFileIcon = 2
)

// PictureFormat connects a media type with a codec.
type PictureFormat struct {
	Name string
	ID   avcodec.ID
}

// PictureFormats lists the formats of pictures. The last two are the names in version 2.
var PictureFormats = []PictureFormat{
	{"image/gif", avcodec.GIF}, {"image/jpeg", avcodec.MJPEG}, {"image/jpg", avcodec.MJPEG}, {"image/jxl", "jpegxl"},
	{"image/png", avcodec.PNG}, {"image/tiff", "tiff"}, {"image/bmp", "bmp"}, {"image/webp", "webp"},
	{"JPG", avcodec.MJPEG}, {"PNG", avcodec.PNG},
}

// Picture is a picture in a tag.
type Picture struct {
	ID          avcodec.ID
	Type        string // One of [PictureTypes].
	Description string
	Data        []byte
}

// Object is a file in a tag.
type Object struct {
	MediaType, FileName, Description string
	Data                             []byte
}

// Private is data that only one program can use.
type Private struct {
	Owner string
	Data  []byte
}

// Chapter is a chapter in a tag.
type Chapter struct {
	Name       string
	Start, End uint32 // In milliseconds.
	Metadata   avutil.Dict
}

// Tag is the contents of ID3v2 tags.
type Tag struct {
	Metadata avutil.Dict // With the general names.
	Pictures []Picture
	Chapters []Chapter
	Privates []Private
	Objects  []Object

	warn, trace func(message string)
}

// Match tells if the bytes are the header of an ID3v2 tag.
//
// Parameters:
//   - b: the bytes.
//   - magic: the first three letters, which are usually "ID3".
func Match(b []byte, magic string) bool {
	return len(b) >= HeaderSize && string(b[:3]) == magic && b[3] != 0xFF && b[4] != 0xFF && (b[6]|b[7]|b[8]|b[9])&0x80 == 0
}

// Size returns the number of bytes in a tag.
//
// Parameters:
//   - b: the header, which [Match] accepted.
func Size(b []byte) int {
	size := HeaderSize + int(size7(b[6:]))
	if b[5]&0x10 != 0 {
		size += HeaderSize // The tag has a footer.
	}
	return size
}

// size7 reads a number that has 7 bits in each of 4 bytes.
//
// Parameters:
//   - b: the bytes.
func size7(b []byte) uint32 {
	return uint32(b[0]&0x7F)<<21 | uint32(b[1]&0x7F)<<14 | uint32(b[2]&0x7F)<<7 | uint32(b[3]&0x7F)
}

// Read reads all ID3v2 tags at the position of a reader.
//
// Parameters:
//   - in: the input. Its reader is after the last tag when the function ends.
//   - magic: refer to [Match].
func Read(in *avformat.Input, magic string) *Tag {
	t := &Tag{warn: in.Warn, trace: in.TraceID3}
	r := in.Reader
	for header := r.Peek(HeaderSize); Match(header, magic); header = r.Peek(HeaderSize) {
		size := size7(header[6:])
		version, flags, end := header[3], header[5], r.Tell()+HeaderSize+int64(size)
		if version == 4 && flags&0x10 != 0 {
			end += HeaderSize
		}
		r.Skip(HeaderSize)
		if version < 2 || version > 4 {
			in.Warn(fmt.Sprintf("ID3v2.%d tag skipped, cannot handle version", version))
		} else if version == 2 && flags&0x40 != 0 {
			in.Warn("ID3v2.2 tag skipped, cannot handle compression")
		} else {
			t.parse(readUpTo(r, int(size)), int(size), version, flags)
		}
		if r.SeekTo(end) != nil {
			break
		}
	}
	t.Metadata.ToGeneric(Names)
	t.Metadata.ToGeneric(names2)
	t.Metadata.ToGeneric(Names4)
	t.mergeDate()
	return t
}

// readUpTo reads bytes, but it does not use much memory if the input is shorter.
//
// Parameters:
//   - r: the reader.
//   - size: the number of bytes.
func readUpTo(r *avformat.Reader, size int) (data []byte) {
	const block = 1 << 20
	for len(data) < size {
		n := min(size-len(data), block)
		data = slices.Grow(data, n)
		got := r.Read(data[len(data):][:n])
		if data = data[:len(data)+got]; got < n {
			break
		}
	}
	return data
}

// WithTags adds the support for ID3v2 tags to the Open function of a demuxer. The metadata of the format has priority.
//
// Parameters:
//   - open: the Open function.
func WithTags(open func(*avformat.Input, *avutil.Options) (avformat.Demuxer, error)) func(*avformat.Input, *avutil.Options) (avformat.Demuxer, error) {
	return func(in *avformat.Input, options *avutil.Options) (avformat.Demuxer, error) {
		tag := Read(in, "ID3")
		d, err := open(in, options)
		if err != nil {
			return nil, err
		}
		if in.Metadata.Len() == 0 {
			in.Metadata = tag.Metadata
		} else if tag.Metadata.Len() > 0 {
			in.Warn("Discarding ID3 tags because more suitable tags were found.")
		}
		tag.Apply(in)
		return d, nil
	}
}

// Apply adds the pictures, the chapters and the private data to an input. It does not add the usual metadata.
//
// Parameters:
//   - in: the input.
func (t *Tag) Apply(in *avformat.Input) {
	for _, p := range t.Pictures {
		if strings.HasPrefix(string(p.Data), "\x89PNG\r\n\x1a\n") {
			p.ID = avcodec.PNG
		}
		s := in.AddPicture(p.ID, p.Data)
		if p.Description != "" {
			s.Metadata.Set("title", p.Description)
		}
		s.Metadata.Set("comment", p.Type)
	}
	for i, c := range t.Chapters {
		if chapter := in.AddChapter(int64(i), avutil.Rational{Num: 1, Den: 1000}, int64(c.Start), int64(c.End), c.Name); chapter != nil {
			for key, value := range c.Metadata.All() {
				chapter.Metadata.Set(key, value)
			}
		}
	}
	t.AddPrivates(&in.Metadata)
}

// AddPrivates adds the private data to metadata.
//
// Parameters:
//   - d: the metadata.
func (t *Tag) AddPrivates(d *avutil.Dict) {
	for _, p := range t.Privates {
		var text strings.Builder
		for _, b := range p.Data {
			if b < 32 || b > 126 || b == '\\' {
				fmt.Fprintf(&text, "\\x%02x", b)
			} else {
				text.WriteByte(b)
			}
		}
		add(d, privatePrefix+p.Owner, text.String())
	}
}

// add adds metadata if the key is not there.
//
// Parameters:
//   - d: the metadata.
//   - key, value: the tag.
func add(d *avutil.Dict, key, value string) {
	if _, found := d.Get(key); !found {
		d.Set(key, value)
	}
}

// These are the flags of a frame.
const (
	flagLength      = 1 << iota // The size of the data without compression comes before the data.
	flagUnsync                  // There is a zero after each byte 0xFF.
	flagEncryption              // Only one program can read the frame.
	flagCompression             // The data has the format of zlib.
)

// parse reads the frames of a tag.
//
// Parameters:
//   - data: the available bytes after the header.
//   - left: the number of bytes that the header gives.
//   - version, flags: the values from the header.
func (t *Tag) parse(data []byte, left int, version, flags uint8) {
	frameHeader := HeaderSize
	if version == 2 {
		frameHeader = 6
	} else if flags&0x40 != 0 {
		// Ignore the extended header. In version 4, its size includes the 4 bytes of the size.
		if len(data) < 4 {
			return
		}
		size := int(size7(data)) + 4
		if version == 4 {
			size -= 4
		}
		if size < 4 {
			t.warn(fmt.Sprintf("ID3v2.%d tag skipped, cannot handle invalid extended header length", version))
			return
		}
		if left -= size; left < 0 {
			t.warn(fmt.Sprintf("ID3v2.%d tag skipped, cannot handle extended header too long.", version))
			return
		}
		data = data[min(size, len(data)):]
	}
	for left >= frameHeader && len(data) >= frameHeader {
		var name string
		var size uint32
		var frameFlags uint16
		if version == 2 {
			name, size = string(data[:3]), uint32(data[3])<<16|uint32(data[4])<<8|uint32(data[5])
		} else {
			name, size, frameFlags = string(data[:4]), binary.BigEndian.Uint32(data[4:]), binary.BigEndian.Uint16(data[8:])
			if version == 4 {
				var ok bool
				if size, ok = frameSize(data[HeaderSize:], size, left-HeaderSize); !ok {
					return
				}
			}
		}
		if size > maxFrame {
			return
		}
		if left -= frameHeader + int(size); left < 0 {
			return
		}
		data = data[frameHeader:]
		frame := data[:min(int(size), len(data))]
		data = data[len(frame):]
		if size == 0 {
			continue
		}
		if name[0] == 0 {
			if name[1] != 0 && !t.wanted(name, version) {
				t.warn("invalid frame id, assuming padding")
			}
			return
		}
		if !t.wanted(name, version) && frameFlags&flagEncryption == 0 {
			if frameFlags&flagLength != 0 && size < 4 {
				return
			}
			continue
		}
		full := size
		if frameFlags&flagLength != 0 {
			if size < 4 || len(frame) < 4 {
				return
			}
			full = binary.BigEndian.Uint32(frame)
			frame, size = frame[4:], size-4
		}
		if frameFlags&flagEncryption != 0 {
			t.warn(fmt.Sprintf("Skipping encrypted ID3v2 frame %s.", name))
			continue
		}
		if flags&0x80 != 0 || frameFlags&flagUnsync != 0 {
			if len(frame) < int(size) {
				t.warn("Failed to read tag data")
				continue
			}
			frame = bytes.ReplaceAll(frame, []byte{0xFF, 0}, []byte{0xFF})
		}
		if frameFlags&flagCompression != 0 {
			if frame = decompress(frame, full); frame == nil {
				t.warn("Failed to uncompress tag")
				continue
			}
		}
		if t.trace != nil {
			t.trace(fmt.Sprintf("ID3v2 frame %s (%d bytes):|%s|", name, len(frame), printable(frame)))
		}
		t.readFrame(name, frame, version)
	}
}

// printable replaces the bytes that are not ASCII text with points.
//
// Parameters:
//   - data: the bytes.
func printable(data []byte) []byte {
	text := bytes.Clone(data)
	for i, b := range text {
		if b < ' ' || b > '~' {
			text[i] = '.'
		}
	}
	return text
}

// frameSize finds the size of a frame of version 4. The number must have 7 bits in each byte, but some programs write
// numbers with 8 bits. Thus examine which size gives the start of a next frame.
//
// Parameters:
//   - data: the available bytes after the header of the frame.
//   - size: the number in the header.
//   - left: the number of bytes from the start of data to the end of the tag.
//
// The second result is false if no size is correct.
func frameSize(data []byte, size uint32, left int) (uint32, bool) {
	if size <= 0x7F {
		return size, true
	}
	usual := size&0x80808080 == 0
	converted := size7(binary.BigEndian.AppendUint32(nil, size))
	if int64(size) > int64(left) {
		if usual {
			return converted, true
		}
		return size, true
	}
	if usual && isBoundary(data, int(converted), left) {
		return converted, true
	}
	return size, isBoundary(data, int(size), left)
}

// isBoundary tells if a frame can end at a position. The end of the tag, zeros, or a different frame must be there.
//
// Parameters:
//   - data: the available bytes.
//   - at: the position.
//   - end: the position of the end of the tag.
func isBoundary(data []byte, at, end int) bool {
	left := end - at
	if left == 0 {
		return true
	}
	data = data[min(at, len(data)):]
	if left < 4 {
		return len(bytes.TrimLeft(data[:min(left, len(data))], "\x00")) == 0
	}
	if len(data) < 4 {
		return false
	}
	if binary.BigEndian.Uint32(data) == 0 {
		return true
	}
	for _, c := range data[:4] {
		if (c < 'A' || c > 'Z') && (c < '0' || c > '9') {
			return false
		}
	}
	if left < HeaderSize {
		return false
	}
	var next uint32
	if len(data) >= 8 {
		if next = binary.BigEndian.Uint32(data[4:]); next&0x80808080 == 0 {
			next = size7(data[4:])
		}
	}
	return int64(next) <= int64(left-HeaderSize)
}

// decompress expands a frame. The result is nil after an error.
//
// Parameters:
//   - data: the data with compression.
//   - size: the largest size of the result.
func decompress(data []byte, size uint32) []byte {
	if int64(size)/32768 > int64(len(data)) {
		return nil
	}
	r, err := zlib.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil
	}
	full, err := io.ReadAll(io.LimitReader(r, int64(size)+1))
	if err != nil || int64(len(full)) > int64(size) || full == nil {
		return nil
	}
	return full
}

// wanted tells if the package uses a frame.
//
// Parameters:
//   - name: the name of the frame.
//   - version: the version of the tag.
func (t *Tag) wanted(name string, version uint8) bool {
	switch name {
	case "USLT", "CHAP", "PRIV":
		return version > 2
	case "COMM", "GEOB", "APIC":
		return version > 2
	case "COM", "GEO", "PIC":
		return version == 2
	}
	return name[0] == 'T'
}

// readFrame reads one frame. It ignores damaged frames.
//
// Parameters:
//   - name: the name of the frame.
//   - data: the data.
//   - version: the version of the tag.
func (t *Tag) readFrame(name string, data []byte, version uint8) {
	ok := true
	switch name {
	case "USLT":
		ok = readComment(&t.Metadata, "lyrics", data)
	case "COM", "COMM":
		ok = readComment(&t.Metadata, "comment", data)
	case "GEO", "GEOB":
		ok = t.readObject(data)
	case "PIC", "APIC":
		t.readPicture(data, version)
	case "CHAP":
		t.readChapter(data, version)
	case "PRIV":
		if owner, rest, good := readText(data, latin); good {
			t.Privates = append(t.Privates, Private{owner, rest})
		}
	default:
		ok = readTextFrame(&t.Metadata, name, data)
	}
	if !ok {
		t.warn(fmt.Sprintf("Error reading frame %s, skipped", name))
	}
}

// encoding tells how a text is stored.
type encoding byte

const (
	latin    encoding = iota
	utf16BOM          // UTF-16 with a mark that gives the order of the bytes.
	utf16BE
	utf8Text
)

// readText reads a text until its end, or until a zero.
//
// Parameters:
//   - data: the bytes.
//   - e: the encoding.
//
// The results are the text, the bytes after it, and false if the bytes are not correct.
func readText(data []byte, e encoding) (text string, rest []byte, ok bool) {
	if len(data) == 0 {
		return "", nil, true
	}
	switch e {
	case latin, utf8Text:
		b, rest, _ := bytes.Cut(data, []byte{0})
		if e == utf8Text {
			return string(b), rest, true
		}
		runes := make([]rune, len(b))
		for i, c := range b {
			runes[i] = rune(c)
		}
		return string(runes), rest, true
	case utf16BOM, utf16BE:
		var order binary.ByteOrder = binary.BigEndian
		if e == utf16BOM {
			if len(data) < 2 {
				return "", nil, false
			}
			mark := binary.BigEndian.Uint16(data)
			data = data[2:]
			switch mark {
			case 0xFFFE:
				order = binary.LittleEndian
			case 0xFEFF:
			case 0: // This is an empty text without a mark.
				return "", data, true
			default:
				return "", nil, false
			}
		}
		var b []byte
		for len(data) > 1 {
			c := rune(order.Uint16(data))
			if data = data[2:]; c == 0 {
				break
			}
			if utf16.IsSurrogate(c) {
				low := rune(0)
				if len(data) > 1 {
					low = rune(order.Uint16(data))
					data = data[2:]
				}
				if c = utf16.DecodeRune(c, low); c == utf8.RuneError {
					break
				}
			}
			b = utf8.AppendRune(b, c)
		}
		return string(b), data, true
	}
	return "", data, true
}

// readTextFrame reads a frame with a name that starts with T.
//
// Parameters:
//   - d: the metadata to change.
//   - name: the name of the frame.
//   - data: the data.
//
// The result is false if the frame is not correct.
func readTextFrame(d *avutil.Dict, name string, data []byte) bool {
	if len(data) == 0 {
		return true
	}
	e := encoding(data[0])
	text, rest, ok := readText(data[1:], e)
	if !ok {
		return false
	}
	switch name {
	case "TCON", "TCO":
		n, found := number(strings.TrimPrefix(text, "("))
		if found && n >= 0 && n < len(genres) {
			text = genres[n]
		}
	case "TXXX", "TXX":
		if name, _, ok = readText(rest, e); !ok {
			return false
		}
		add(d, text, name)
		return true
	}
	if text != "" {
		add(d, name, text)
	}
	return true
}

// readComment reads a frame that has a language and a description. The key is the name, the description and the language with
// "-" between them.
//
// Parameters:
//   - d: the metadata to change.
//   - key: the general name of the frame.
//   - data: the data.
//
// The result is false if the frame is not correct.
func readComment(d *avutil.Dict, key string, data []byte) bool {
	if len(data) < 4 {
		return true
	}
	e, code := encoding(data[0]), data[1:4]
	if end := bytes.IndexByte(code, 0); end >= 0 {
		code = code[:end]
	}
	lang := strings.Map(func(c rune) rune {
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		return c
	}, string(code))
	if lang == "xxx" || lang == "und" {
		lang = "" // The language is not known.
	}
	description, rest, ok := readText(data[4:], e)
	if !ok {
		return false
	}
	text, _, ok := readText(rest, e)
	if !ok {
		return false
	}
	if description == "" {
		if len(lang) == 3 {
			key += "-" + lang
		}
	} else {
		key += "-" + description
		if lang != "" {
			key += "-" + lang
		} else if n := len(description); n == 3 && isLanguage(description) ||
			n > 4 && description[n-4] == '-' && isLanguage(description[n-3:]) {
			key += "-und" // Without this, the end of the description looks like a language.
		}
	}
	add(d, key, text)
	return true
}

// isLanguage tells if a text is the code of a language.
//
// Parameters:
//   - code: the text.
func isLanguage(code string) bool { return language.Convert(code, language.Bibliographic) != "" }

// readObject reads a frame that contains a file.
//
// Parameters:
//   - data: the data.
//
// The result is false if the frame is not correct.
func (t *Tag) readObject(data []byte) bool {
	if len(data) == 0 {
		return true
	}
	e := encoding(data[0])
	media, rest, ok := readText(data[1:], latin)
	if !ok || len(rest) == 0 {
		return false
	}
	file, rest, ok := readText(rest, e)
	if !ok || len(rest) == 0 {
		return false
	}
	description, rest, ok := readText(rest, e)
	if !ok {
		return false
	}
	t.Objects = append(t.Objects, Object{media, file, description, rest})
	return true
}

// readPicture reads a frame that contains a picture.
//
// Parameters:
//   - data: the data.
//   - version: the version of the tag.
func (t *Tag) readPicture(data []byte, version uint8) {
	if len(data) <= 4 || version == 2 && len(data) <= 6 {
		return
	}
	e, media, rest := encoding(data[0]), "", data[1:]
	if version == 2 {
		media, rest = string(rest[:3]), rest[3:]
	} else {
		b, after, found := bytes.Cut(rest, []byte{0})
		if !found || len(after) == 0 {
			return
		}
		media, rest = string(b[:min(len(b), 63)]), after
	}
	i := slices.IndexFunc(PictureFormats, func(f PictureFormat) bool { return strings.EqualFold(f.Name, media) })
	if i < 0 {
		t.warn(fmt.Sprintf("Unknown attached picture mimetype: %s, skipping.", media))
		return
	}
	kind := int(rest[0])
	if kind >= len(PictureTypes) {
		t.warn(fmt.Sprintf("Unknown attached picture type %d.", kind))
		kind = 0
	}
	description, rest, ok := readText(rest[1:], e)
	if !ok {
		t.warn("Error decoding attached picture description.")
		return
	}
	if len(rest) > 0 {
		// Some programs add spaces, because two pictures must not have the same description.
		t.Pictures = append(t.Pictures, Picture{PictureFormats[i].ID, PictureTypes[kind], strings.TrimRight(description, " "), rest})
	}
}

// readChapter reads a frame that contains a chapter.
//
// Parameters:
//   - data: the data.
//   - version: the version of the tag.
func (t *Tag) readChapter(data []byte, version uint8) {
	name, rest, _ := readText(data, latin)
	if len(rest) < 16 {
		return
	}
	c := Chapter{Name: name, Start: binary.BigEndian.Uint32(rest), End: binary.BigEndian.Uint32(rest[4:])}
	for rest = rest[16:]; len(rest) > HeaderSize; {
		size := binary.BigEndian.Uint32(rest[4:])
		if version == 4 {
			size = size7(rest[4:])
		}
		name := string(rest[:4])
		if rest = rest[HeaderSize:]; int64(size) > int64(len(rest)) {
			t.warn(fmt.Sprintf("Invalid ID3v2 chapter subframe %s size %d, keeping the chapter", name, size))
			break
		}
		if name[0] == 'T' {
			readTextFrame(&c.Metadata, name, rest[:size])
		}
		rest = rest[size:]
	}
	c.Metadata.ToGeneric(Names)
	c.Metadata.ToGeneric(Names4)
	t.Chapters = append(t.Chapters, c)
}

// mergeDate makes the tag "date" from the frames of versions 2 and 3, which have the year, the day and the time in different
// frames.
func (t *Tag) mergeDate() {
	// take removes one of the frames and returns its 4 digits.
	take := func(names ...string) string {
		for _, name := range names {
			if text, ok := t.Metadata.GetExact(name); ok && len(text) == 4 && strings.Trim(text, "0123456789") == "" {
				for _, name := range names {
					t.Metadata.Delete(name)
				}
				return text
			}
		}
		return ""
	}
	date := take("TYER", "TYE")
	if date == "" {
		return
	}
	if day := take("TDAT", "TDA"); day != "" {
		date += "-" + day[2:] + "-" + day[:2]
		if hour := take("TIME", "TIM"); hour != "" {
			date += " " + hour[:2] + ":" + hour[2:]
		}
	}
	t.Metadata.Set("date", date)
}

// MediaType returns the media type for a codec, or an empty text if a tag cannot contain such pictures.
//
// Parameters:
//   - id: the codec.
func MediaType(id avcodec.ID) string {
	for _, f := range PictureFormats {
		if f.ID == id {
			return f.Name
		}
	}
	return ""
}

// PictureType returns the position in [PictureTypes] for a stream, or zero.
//
// Parameters:
//   - s: the stream. Its metadata "comment" is the type.
func PictureType(s *avformat.Stream) int {
	text, _ := s.Metadata.Get("comment")
	return max(slices.IndexFunc(PictureTypes[:], func(name string) bool { return strings.EqualFold(name, text) }), 0)
}
