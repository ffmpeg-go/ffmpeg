// EBU STL decoder
// Copyright (C) 2010 Laurent Aimar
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

// Ported to Go from modules/codec/stl.c in VLC 4.0 (development version).

package timedtext

import (
	"bytes"
	"fmt"
	"strconv"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/ass"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/charset"
)

func init() {
	register("ebu_stl", "EBU STL subtitle", newBroadcastReader)
}

// These are the sizes and the positions in the header of the file and in a block.
const (
	broadcastHeaderSize = 1024
	displayPosition     = 11 // The type of the display: '1' and '2' are teletext.
	characterSet        = 12
	rowsPosition        = 253 // The number of rows on the screen.

	blockSize             = 128
	verticalPosition      = 13
	justificationPosition = 14
	textPosition          = 16
)

// These are the codes in a text. The codes below them are those of teletext, and all other codes from 0x20 are characters.
const (
	broadcastItalic       = 0x80 // The next code switches the property off.
	broadcastUnderline    = 0x82
	broadcastBox          = 0x84
	broadcastLineBreak    = 0x8A
	broadcastEnd          = 0x8F
	broadcastSecondLetter = 0xA0 // The first character after the codes.
	lastTeletextColor     = 7
)

// broadcastReader reads EBU STL. A packet contains the blocks of one subtitle.
type broadcastReader struct {
	characters string // The name of the character set.
	rows       int
	opaque     bool // The text has a box around it, as in teletext.
}

// newBroadcastReader makes the reader. Refer to [register].
func newBroadcastReader(stream *avcodec.Parameters, header *ass.Header) (reader, error) {
	file := stream.Extradata
	if len(file) < broadcastHeaderSize {
		return nil, fmt.Errorf("the header of the EBU STL file has %d bytes, not %d: %w", len(file), broadcastHeaderSize, avutil.ErrInvalidData)
	}
	r := &broadcastReader{rows: 23}
	number, err := strconv.Atoi(string(file[characterSet : characterSet+2]))
	names := []string{"ISO6937", "ISO-8859-5", "ISO-8859-6", "ISO-8859-7", "ISO-8859-8"}
	if err != nil || number >= len(names) {
		return nil, fmt.Errorf("the character set %q of the EBU STL file is not known: %w", file[characterSet:characterSet+2], avutil.ErrInvalidData)
	}
	r.characters = names[number]
	if rows, err := strconv.Atoi(string(bytes.TrimSpace(file[rowsPosition : rowsPosition+2]))); err == nil && rows > 0 {
		r.rows = rows
	}
	if display := file[displayPosition]; display == '1' || display == '2' {
		header.BorderStyle = opaqueBox
	}
	return r, nil
}

// opaqueBox is the border style for a rectangle behind the text.
const opaqueBox = 3

// read implements [reader].
func (r *broadcastReader) read(p *avcodec.Packet) ([]screen, error) {
	if len(p.Data) < blockSize {
		return nil, fmt.Errorf("the EBU STL packet is too small: %w", avutil.ErrInvalidData)
	}
	first := p.Data[:blockSize]
	var codes []byte
	for data := p.Data; len(data) >= blockSize; data = data[blockSize:] {
		part, _, _ := bytes.Cut(data[textPosition:blockSize], []byte{broadcastEnd})
		codes = append(codes, part...)
	}
	text := ass.NewText(ass.NewLook())
	look := ass.NewLook()
	for row := range bytes.SplitSeq(codes, []byte{broadcastLineBreak}) {
		r.readRow(text, &look, row)
	}
	content := text.String()
	if content == "" {
		return nil, nil
	}

	l := usualLayout
	if side := int(first[justificationPosition]); side >= 1 && side <= 3 {
		l.horizontal = side - 1
	}
	// The position is that of the first row. The subtitles at the bottom of the screen can have a few rows more or less.
	if row := int(first[verticalPosition]); row > 0 && row < r.rows/2 {
		l.vertical = top
	}
	return []screen{{texts: []string{l.markup() + content}}}, nil
}

// readRow adds a row to a text. It ignores the spaces at the start and at the end, and it ignores empty rows. Files for
// teletext have an empty row after characters with the double height. Most programs use this height for all of the text, thus
// the function does not change the size.
//
// Parameters:
//   - text: the text.
//   - look: the look of the text. Only italic and underlined text continues in the next row.
//   - row: the characters and the codes.
func (r *broadcastReader) readRow(text *ass.Text, look *ass.Look, row []byte) {
	look.Color = ass.DefaultColor
	spaces, isEmpty := 0, true
	for len(row) > 0 {
		size := 0
		for size < len(row) && isBroadcastCharacter(row[size]) && row[size] != ' ' {
			size++
		}
		if size > 0 {
			word := r.decode(row[:size])
			if isEmpty {
				text.NewLine()
			} else {
				word = string(bytes.Repeat([]byte(" "), spaces)) + word
			}
			text.Add(word, *look)
			row, spaces, isEmpty = row[size:], 0, false
			continue
		}
		code := row[0]
		row = row[1:]
		switch {
		case code == broadcastItalic || code == broadcastItalic+1:
			look.Italic = code == broadcastItalic
			continue
		case code == broadcastUnderline || code == broadcastUnderline+1:
			look.Underline = code == broadcastUnderline
			continue
		case code >= broadcastBox && code < broadcastSecondLetter:
			continue
		case code <= lastTeletextColor:
			look.Color = ass.Color(255*(code&1), 255*(code>>1&1), 255*(code>>2), 255)
		}
		spaces++ // A space, or a code of teletext, which uses the space of one character.
	}
}

// isBroadcastCharacter tells if a code is a character.
//
// Parameters:
//   - code: the code.
func isBroadcastCharacter(code byte) bool {
	return code >= ' ' && code < 0x7F || code >= broadcastSecondLetter
}

// decode converts characters to UTF-8. It ignores incorrect characters.
//
// Parameters:
//   - word: the characters.
func (r *broadcastReader) decode(word []byte) string {
	if r.characters == "ISO6937" {
		word = bytes.ReplaceAll(word, []byte{0xA4}, []byte{'$'}) // The standard for the files has this character in addition.
	}
	if text, err := charset.Decode(r.characters, word); err == nil {
		return text
	}
	var result string
	for len(word) > 0 {
		size := 1
		text, err := charset.Decode(r.characters, word[:1])
		if err != nil && len(word) > 1 {
			if text, err = charset.Decode(r.characters, word[:2]); err == nil {
				size = 2 // An accent and its letter.
			}
		}
		if err == nil {
			result += text
		}
		word = word[size:]
	}
	return result
}
