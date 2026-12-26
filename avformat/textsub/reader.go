// Text in subtitle files
// Copyright (c) 2012 Clément Bœsch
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

// Ported to Go from libavformat/subtitles.c in FFmpeg 9.1.

package textsub

import (
	"bytes"
	"encoding/binary"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/avsuite-go/ffmpeg/avformat"
)

// textReader reads the characters of a subtitle file. It converts UTF-16 to UTF-8, and it removes the mark at the start of the
// file. A zero character is the end of the file, but a file can have such characters by mistake.
type textReader struct {
	in          *avformat.Reader
	order       binary.ByteOrder  // The order of the bytes in UTF-16, or nil for all other character sets.
	buffer      [utf8.UTFMax]byte // The bytes that the program read from the file, but did not use.
	first, last int               // The positions of these bytes in the buffer.
}

// newTextReader makes a reader.
//
// Parameters:
//   - in: the file, at its start.
func newTextReader(in *avformat.Reader) *textReader {
	r := &textReader{in: in}
	r.buffer[0], r.buffer[1] = in.Byte(), in.Byte()
	switch string(r.buffer[:2]) {
	case "\xFF\xFE":
		r.order = binary.LittleEndian
	case "\xFE\xFF":
		r.order = binary.BigEndian
	default:
		r.buffer[2] = in.Byte()
		if string(r.buffer[:3]) != "\uFEFF" {
			r.last = 3
		}
	}
	return r
}

// newProbeReader makes a reader for the start of a file.
//
// Parameters:
//   - start: the first bytes of the file.
func newProbeReader(start []byte) *textReader { return newTextReader(avformat.NewMemoryReader(start)) }

// position returns the position of the next byte in the file.
func (r *textReader) position() int64 { return r.in.Tell() - int64(r.last-r.first) }

// atEnd tells if there are no more bytes.
func (r *textReader) atEnd() bool { return r.first == r.last && r.in.EOF() }

// read returns the next byte of the text, or zero at the end of the file.
func (r *textReader) read() byte {
	if r.first == r.last {
		if r.order == nil {
			return r.in.Byte()
		}
		c := rune(r.in.Uint16(r.order))
		if utf16.IsSurrogate(c) {
			if c = utf16.DecodeRune(c, rune(r.in.Uint16(r.order))); c == utf8.RuneError {
				return 0
			}
		}
		if c == 0 {
			return 0
		}
		r.first, r.last = 0, utf8.EncodeRune(r.buffer[:], c)
	}
	r.first++
	return r.buffer[r.first-1]
}

// peek returns the next byte, and keeps it in the reader.
func (r *textReader) peek() byte {
	if r.first < r.last {
		return r.buffer[r.first]
	}
	c := r.read()
	switch {
	case r.order != nil && c != 0:
		r.first--
	case !r.in.EOF():
		r.buffer[0], r.first, r.last = c, 0, 1
	}
	return c
}

// skipLineBreaks goes to the first character that is not a line break.
func (r *textReader) skipLineBreaks() {
	for r.peek() == '\r' || r.peek() == '\n' {
		r.read()
	}
}

// line reads a line without its line break.
//
// Parameters:
//   - line: the memory for the line.
//   - most: the largest number of bytes. A longer line gives several results.
//
// The result ok is false if the text has a zero character.
func (r *textReader) line(line []byte, most int) (result []byte, ok bool) {
	line = line[:0]
	for len(line) < most {
		c := r.read()
		if c == 0 {
			return line, r.atEnd()
		}
		if isLineBreak(c) {
			break
		}
		line = append(line, c)
	}
	for r.peek() == '\r' {
		r.read()
	}
	if r.peek() == '\n' {
		r.read()
	}
	return line, true
}

// chunk reads the text before the next empty line. It ignores the empty lines before the text. The result is empty at the end
// of the file.
//
// Parameters:
//   - text: the memory for the text.
func (r *textReader) chunk(text []byte) []byte {
	const mostBreaks = 4
	var breaks [mostBreaks]byte
	waiting, lines, afterReturn := 0, 0, false // The line breaks that are not in the text yet.
	text = text[:0]
	for {
		c := r.read()
		if c == 0 {
			return text
		}
		if !isLineBreak(c) {
			text = append(append(text, breaks[:waiting]...), c)
			waiting, lines = 0, 0
			continue
		}
		if len(text) == 0 {
			continue
		}
		if c == '\n' || afterReturn {
			lines++
		}
		if lines == 2 {
			return text
		}
		breaks[waiting] = c
		if waiting++; waiting == mostBreaks {
			return text
		}
		afterReturn = c == '\r'
	}
}

// isLineBreak tells if a character is a part of a line break.
//
// Parameters:
//   - c: the character.
func isLineBreak(c byte) bool { return c == '\r' || c == '\n' }

// cutLine returns the first line and the text after its line break.
//
// Parameters:
//   - text: the text.
func cutLine(text []byte) (line, rest []byte) {
	end := bytes.IndexAny(text, "\r\n")
	if end < 0 {
		return text, nil
	}
	rest = bytes.TrimPrefix(text[end:], []byte("\r"))
	return text[:end], bytes.TrimPrefix(rest, []byte("\n"))
}
