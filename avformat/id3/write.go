// ID3v2 writer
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

// Ported to Go from libavformat/id3v2enc.c in FFmpeg 9.1.

package id3

import (
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"strings"
	"unicode/utf16"

	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// These are the names of the frames that contain only a text, for all versions, for version 4 and for version 3.
var (
	textFrames = nameSet("TALB TBPM TCOM TCON TCOP TDLY TENC TEXT TFLT TIT1 TIT2 TIT3 TKEY TLAN TLEN TMED TOAL TOFN TOLY TOPE " +
		"TOWN TPE1 TPE2 TPE3 TPE4 TPOS TPUB TRCK TRSN TRSO TSRC TSSE")
	textFrames4 = nameSet("TDEN TDOR TDRC TDRL TDTG TIPL TMCL TMOO TPRO TSOA TSOP TSOT TSST")
	textFrames3 = nameSet("TDAT TIME TORY TRDA TSIZ TYER")
)

// nameSet makes a set from a list of names.
//
// Parameters:
//   - names: the names with spaces between them.
func nameSet(names string) map[string]bool {
	set := map[string]bool{}
	for _, name := range strings.Fields(names) {
		set[name] = true
	}
	return set
}

// commentFrames lists the frames that have a language and a description.
var commentFrames = []struct{ key, frame string }{{"comment", "COMM"}, {"lyrics", "USLT"}}

const (
	minPadding    = 10 // Some programs do not show the picture if there is less padding.
	maxTag        = 1<<28 - 1
	defaultOffset = 0xFFFFFFFF // A chapter with this value has no position in bytes.
)

// Writer makes an ID3v2 tag.
type Writer struct {
	version byte
	data    []byte
}

// NewWriter starts a tag.
//
// Parameters:
//   - version: the version of the tag, 3 or 4.
//   - magic: the first three letters, which are usually "ID3".
func NewWriter(version int, magic string) *Writer {
	return &Writer{byte(version), append([]byte(magic), byte(version), 0, 0, 0, 0, 0, 0)}
}

// Finish adds the padding and returns the full tag.
//
// Parameters:
//   - padding: the number of empty bytes. A negative number selects the usual one.
func (w *Writer) Finish(padding int) []byte {
	w.data = append(w.data, make([]byte, max(min(padding, maxTag-(len(w.data)-HeaderSize)), minPadding))...)
	putSize7(w.data[6:], len(w.data)-HeaderSize)
	return w.data
}

// putSize7 writes a number with 7 bits in each of 4 bytes.
//
// Parameters:
//   - dst: the bytes.
//   - size: the number.
func putSize7(dst []byte, size int) {
	for i := range 4 {
		dst[i] = byte(size >> (21 - 7*i) & 0x7F)
	}
}

// frame adds a frame to data.
//
// Parameters:
//   - dst: the data.
//   - name: the name of the frame.
//   - contents: its contents.
func (w *Writer) frame(dst []byte, name string, contents []byte) []byte {
	dst = append(dst, name...)
	size := binary.BigEndian.AppendUint32(nil, uint32(len(contents)))
	if w.version != 3 {
		putSize7(size, len(contents))
	}
	dst = append(append(dst, size...), 0, 0) // The flags are zero.
	return append(dst, contents...)
}

// encoding returns the best encoding for texts. Version 3 does not have UTF-8, thus it needs UTF-16 for other characters
// than ASCII.
//
// Parameters:
//   - texts: the texts.
func (w *Writer) encoding(texts ...string) encoding {
	if w.version != 3 {
		return utf8Text
	}
	for _, c := range []byte(strings.Join(texts, "")) {
		if c >= 128 {
			return utf16BOM
		}
	}
	return latin
}

// appendText adds a text and the zero after it.
//
// Parameters:
//   - dst: the bytes.
//   - text: the text.
//   - e: the encoding.
func appendText(dst []byte, text string, e encoding) []byte {
	if e != utf16BOM {
		return append(append(dst, text...), 0)
	}
	dst = append(dst, 0xFF, 0xFE)
	for _, c := range utf16.Encode([]rune(text)) {
		dst = binary.LittleEndian.AppendUint16(dst, c)
	}
	return append(dst, 0, 0)
}

// texts adds a frame that contains only texts.
//
// Parameters:
//   - dst: the data.
//   - name: the name of the frame.
//   - texts: the texts.
func (w *Writer) texts(dst []byte, name string, texts ...string) []byte {
	e := w.encoding(texts...)
	contents := []byte{byte(e)}
	for _, text := range texts {
		contents = appendText(contents, text, e)
	}
	return w.frame(dst, name, contents)
}

// splitComment reads the language and the description in a key such as "comment-description-eng".
//
// Parameters:
//   - key: the key.
//   - generic: the first word of the key.
//   - frame: the name of the frame, which is also a correct key.
//
// The last result is false if the key is not for this frame.
func splitComment(key, generic, frame string) (code, description string, ok bool) {
	const unknown = "und"
	if key == frame || key == generic {
		return unknown, "", true
	}
	suffix, ok := strings.CutPrefix(key, generic+"-")
	if !ok {
		return "", "", false
	}
	valid := func(code string) bool { return len(code) == 3 && isLanguage(code) }
	dash := strings.LastIndexByte(suffix, '-')
	switch last := suffix[dash+1:]; {
	case dash < 0 && valid(last):
		return last, "", true
	case dash >= 0 && valid(last):
		return last, suffix[:dash], true
	case dash >= 0 && last == "":
		return unknown, suffix[:dash], true // The language is empty, thus the last word is not a language.
	}
	return unknown, suffix, true
}

// tag adds the frame for one entry of the metadata.
//
// Parameters:
//   - dst: the data.
//   - key, value: the entry.
func (w *Writer) tag(dst []byte, key, value string) ([]byte, error) {
	for _, c := range commentFrames {
		if code, description, ok := splitComment(key, c.key, c.frame); ok {
			e := w.encoding(description, value)
			contents := append([]byte{byte(e)}, code...)
			return w.frame(dst, c.frame, appendText(appendText(contents, description, e), value, e)), nil
		}
	}
	own := textFrames4
	if w.version == 3 {
		own = textFrames3
	}
	if textFrames[key] || own[key] {
		return w.texts(dst, key, value), nil
	}
	if owner, ok := strings.CutPrefix(key, privatePrefix); ok {
		data, err := unescape(value)
		if err != nil {
			return nil, fmt.Errorf("metadata tag '%s': %w", key, err)
		}
		return w.frame(dst, "PRIV", append(append([]byte(owner), 0), data...)), nil
	}
	return w.texts(dst, "TXXX", key, value), nil
}

// unescape returns the bytes of private data. Refer to [Tag.Apply] for the opposite operation.
//
// Parameters:
//   - text: the text, where "\x" and two digits is a byte.
func unescape(text string) (data []byte, err error) {
	for {
		plain, rest, found := strings.Cut(text, `\x`)
		data = append(data, plain...)
		if !found {
			return data, nil
		}
		digits := rest[:min(2, len(rest))]
		value, err := hex.DecodeString(digits)
		if err != nil || len(value) != 1 {
			return nil, fmt.Errorf(`invalid escape '\x%s': %w`, digits, avutil.ErrInvalidData)
		}
		data, text = append(data, value...), rest[2:]
	}
}

// tags adds the frames for metadata.
//
// Parameters:
//   - dst: the data.
//   - metadata: the metadata. The function changes the names to those of the file format.
func (w *Writer) tags(dst []byte, metadata *avutil.Dict) (_ []byte, err error) {
	metadata.ToNative(Names)
	if w.version == 3 {
		splitDate(metadata)
	} else {
		metadata.ToNative(Names4)
	}
	for key, value := range metadata.All() {
		if dst, err = w.tag(dst, key, value); err != nil {
			return nil, err
		}
	}
	return dst, nil
}

// splitDate changes a date "YYYY-MM-DD" to the two frames of version 3.
//
// Parameters:
//   - metadata: the metadata.
func splitDate(metadata *avutil.Dict) {
	var split avutil.Dict
	for key, value := range metadata.All() {
		year, rest, _ := strings.Cut(value, "-")
		if !strings.EqualFold(key, "date") || strings.Trim(year, "0123456789") != "" {
			split.Set(key, value)
			continue
		}
		split.Set("TYER", value[:min(len(value), 4)])
		if day, ok := dayAndMonth(rest); ok {
			split.Set("TDAT", day)
		}
	}
	*metadata = split
}

// dayAndMonth changes "MM-DD" to "DDMM". The second result is false if the text has a different form.
//
// Parameters:
//   - text: the text. A space and other characters can come after the date.
func dayAndMonth(text string) (string, bool) {
	between := func(i int, last byte) bool { return text[i] >= '0' && text[i] <= last }
	if len(text) < 5 || !between(0, '1') || !between(1, '9') || text[2] != '-' || !between(3, '3') || !between(4, '9') ||
		len(text) > 5 && text[5] != ' ' {
		return "", false
	}
	return text[3:5] + text[:2], true
}

// AddMetadata adds the metadata and the chapters of an output.
//
// Parameters:
//   - out: the output. The function changes the names of its metadata to those of the file format.
func (w *Writer) AddMetadata(out *avformat.Output) (err error) {
	out.NormalizeCreationTime()
	if w.data, err = w.tags(w.data, &out.Metadata); err != nil || len(out.Chapters) == 0 {
		return err
	}
	name := func(i int) string { return fmt.Sprintf("ch%d\x00", i) }
	contents := append([]byte("toc\x00"), 3, byte(len(out.Chapters))) // This is the only table, and its entries are in order.
	for i := range out.Chapters {
		contents = append(contents, name(i)...)
	}
	w.data = w.frame(w.data, "CTOC", contents)
	for i, c := range out.Chapters {
		contents = []byte(name(i))
		for _, time := range []int64{c.Start, c.End} {
			contents = binary.BigEndian.AppendUint32(contents, uint32(avutil.RescaleTime(time, c.TimeBase, avutil.Rational{Num: 1, Den: 1000})))
		}
		contents = binary.BigEndian.AppendUint32(contents, defaultOffset)
		contents = binary.BigEndian.AppendUint32(contents, defaultOffset)
		if contents, err = w.tags(contents, &c.Metadata); err != nil {
			return err
		}
		w.data = w.frame(w.data, "CHAP", contents)
	}
	return nil
}

// AddPicture adds the picture of a stream.
//
// Parameters:
//   - s: the stream. The metadata "comment" is the type of the picture, and "title" is its description.
//   - data: the picture.
func (w *Writer) AddPicture(s *avformat.Stream, data []byte) error {
	mediaType := MediaType(s.ID)
	if mediaType == "" {
		return fmt.Errorf("no mimetype is known for stream %d, cannot write an attached picture: %w", s.Index, avutil.ErrInvalidData)
	}
	description, _ := s.Metadata.Get("title")
	e := w.encoding(description)
	contents := append([]byte{byte(e)}, mediaType...)
	contents = append(contents, 0, byte(PictureType(s)))
	w.data = w.frame(w.data, "APIC", append(appendText(contents, description, e), data...))
	return nil
}
