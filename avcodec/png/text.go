// PNG image format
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

// Ported to Go from libavcodec/pngdec.c in FFmpeg 9.1.

package png

import (
	"bytes"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/internal/cscan"
	"github.com/avsuite-go/ffmpeg/internal/inflate"
)

// largestText is the largest size of a decompressed chunk. Larger chunks can be an attack.
const largestText = 16 << 20

// decompress returns the contents of a compressed chunk.
//
// Parameters:
//   - data: the compressed data.
func decompress(data []byte) ([]byte, error) {
	text, err := new(inflate.Decoder).All(data, largestText)
	if err != nil {
		return nil, picture.Invalid("compressed chunk")
	}
	return text, nil
}

// readText reads the chunks tEXt and zTXt. It ignores an incorrect chunk.
//
// Parameters:
//   - data: the contents.
//   - compressed: the text is compressed.
func (d *decoder) readText(data []byte, compressed bool) {
	name, text, found := bytes.Cut(data, []byte{0})
	if !found {
		return
	}
	if compressed {
		if len(text) == 0 || text[0] != 0 {
			return
		}
		var err error
		if text, err = decompress(text[1:]); err != nil {
			return
		}
	}
	text, _, _ = bytes.Cut(text, []byte{0})
	if string(name) == "Raw profile type exif" {
		if data, correct := parseEXIF(string(text)); correct {
			d.exif = data
			return
		}
		d.exif = nil
	}
	d.metadata.Set(fromLatin1(name), fromLatin1(text))
}

// fromLatin1 converts text in the character set ISO 8859-1.
//
// Parameters:
//   - text: the text.
func fromLatin1(text []byte) string {
	var b strings.Builder
	for _, c := range text {
		b.WriteRune(rune(c))
	}
	return b.String()
}

// parseEXIF reads the properties of a camera that ImageMagick puts in a text. The text has the word "exif", the number of
// bytes, and the bytes as hexadecimal numbers.
//
// Parameters:
//   - text: the text.
//
// The result correct is false if the text has a different format.
func parseEXIF(text string) (data []byte, correct bool) {
	const start = "Exif\x00\x00" // The bytes before the data.
	control := func(r rune) bool { return r <= ' ' || r >= 0x7F }
	_, text, _ = strings.Cut(text, "\n")
	text, found := strings.CutPrefix(text, "exif")
	if !found {
		return nil, false
	}
	text = strings.TrimLeftFunc(text, control)
	size, digits := cscan.Integer(text, 10)
	text = strings.TrimLeftFunc(text[digits:], control)
	if size < 10 || int64(len(text)) < 2*size {
		return nil, false
	}
	text = text[2*len(start):]
	data = make([]byte, 0, size-int64(len(start)))
	digit := byte(0)
	for i, count := 0, 0; i < len(text) && len(data) < cap(data); i++ {
		switch c := text[i]; {
		case c >= '0' && c <= '9':
			digit = digit<<4 | (c - '0')
		case c >= 'a' && c <= 'f':
			digit = digit<<4 | (c - 'a' + 10)
		default:
			continue
		}
		if count++; count%2 == 0 {
			data = append(data, digit)
		}
	}
	return data, len(data) == cap(data)
}
