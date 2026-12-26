// XBM image format
// Copyright (c) 2012 Paul B Mahol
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

// Ported to Go from libavcodec/xbmdec.c in FFmpeg 9.1.

package still

import (
	"bytes"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/cscan"
)

// readXBM reads an XBM file, which is the source text of a C program. Refer to [picture.Function].
func readXBM(b *picture.Base, data []byte) (*avutil.Frame, error) {
	b.Stream.PixelFormat = avutil.PixelFormatMONOWHITE
	if err := b.SetSize(findNumber(data, "_width"), findNumber(data, "_height")); err != nil {
		return nil, err
	}
	f, err := b.NewFrame()
	if err != nil {
		return nil, err
	}
	start := bytes.IndexByte(data, '{')
	if start < 0 {
		if start = bytes.IndexByte(data, '('); start < 0 {
			return nil, picture.Invalid("start of the image")
		}
	}
	text := hexText{data, start + 1}
	size := (f.Width + 7) / 8
	for y := range f.Height {
		row := picture.Row(f, 0, y)[:size]
		for len(row) > 0 {
			// Each number has one byte or two bytes.
			text.findNumber()
			first, found := text.number()
			if !found {
				return nil, picture.Invalid("number in the image")
			}
			row[0] = bits.Reverse8(first)
			if row = row[1:]; len(row) == 0 {
				break
			}
			if second, found := text.number(); found {
				row[0] = bits.Reverse8(second)
				row = row[1:]
			}
		}
	}
	return f, nil
}

// findNumber returns the first number after a word, or a negative number if there is none.
//
// Parameters:
//   - data: the text.
//   - word: the word.
func findNumber(data []byte, word string) int {
	at := bytes.Index(data, []byte(word))
	if at < 0 {
		return -1
	}
	const longest = 32 // The number of characters that a number can have.
	for rest := data[at+len(word):]; len(rest) > 0; rest = rest[1:] {
		var number int
		if cscan.Scan(string(rest[:min(len(rest), longest)]), "%d", &number) == 1 {
			return number
		}
	}
	return -1
}

// hexText reads hexadecimal numbers from a text.
type hexText struct {
	data []byte
	pos  int
}

// findNumber goes to the first position after the start of a number, "0x" or "$".
func (t *hexText) findNumber() {
	for t.pos < len(t.data) && t.data[t.pos] != 'x' && t.data[t.pos] != '$' {
		t.pos++
	}
	t.pos++
}

// number reads a maximum of two digits. The second result is false if there is no digit.
func (t *hexText) number() (value byte, found bool) {
	for range 2 {
		digit, correct := t.digit()
		if !correct {
			break
		}
		value, found = value<<4|digit, true
		t.pos++
	}
	return value, found
}

// digit returns the value of the character at the position. The second result is false if it is not a digit.
func (t *hexText) digit() (value byte, correct bool) {
	if t.pos >= len(t.data) {
		return 0, false
	}
	switch c := t.data[t.pos]; {
	case c >= '0' && c <= '9':
		return c - '0', true
	case c|0x20 >= 'a' && c|0x20 <= 'f':
		return c | 0x20 - 'a' + 10, true
	}
	return 0, false
}
