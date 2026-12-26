// Decoder for JACOsub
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

// Ported to Go from libavcodec/jacosubdec.c in FFmpeg 9.1.

package textsub

import (
	"fmt"
	"strings"
	"time"

	"github.com/avsuite-go/ffmpeg/avcodec"
)

func init() {
	registerDecoder("jacosub", "JACOsub subtitle", "jacosub", convertJACOsub)
}

const (
	largestJACOsub      = 512
	longestJACOsubStart = 127 // The largest number of characters in the directives.
)

// jacoSubCode is a sequence of characters with a special function.
type jacoSubCode struct {
	code    string
	markup  string
	hasName bool   // The name of a color or of a font, with one character, comes after the code. The decoder ignores it.
	layout  string // The layout for the present time, or empty.
}

// jacoSubCodes lists the codes.
var jacoSubCodes = []jacoSubCode{
	{code: `\~`, markup: "~"}, {code: "~", markup: `{\h}`}, {code: `\n`, markup: lineBreak},
	{code: `\D`, layout: "02 Jan 2006"}, {code: `\T`, layout: "15:04"}, {code: `\N`, markup: `{\r}`},
	{code: `\I`, markup: `{\i1}`}, {code: `\i`, markup: `{\i0}`}, {code: `\B`, markup: `{\b1}`}, {code: `\b`, markup: `{\b0}`},
	{code: `\U`, markup: `{\u1}`}, {code: `\u`, markup: `{\u0}`}, {code: `\C`, hasName: true}, {code: `\F`, hasName: true},
}

// convertJACOsub is the [ass.Converter] for JACOsub. The packet starts with two times, which the function ignores.
//
// Parameters:
//   - p: the packet.
func convertJACOsub(p *avcodec.Packet) (text string, ok bool, err error) {
	text = strings.TrimLeft(beforeZero(p.Data), spaces)
	for range 2 {
		if _, text, ok = strings.Cut(text, " "); !ok {
			return "", false, nil
		}
	}
	return fromJACOsub(text), true, nil
}

// fromJACOsub converts the directives and the text of a line.
//
// Parameters:
//   - text: the text.
func fromJACOsub(text string) string {
	var out []byte
	if text != "" && (text[0]|0x20 >= 'a' && text[0]|0x20 <= 'z' || text[0] == '[') {
		size := 1
		for size < len(text) && size < longestJACOsubStart && !isSpace(text[size]) {
			size++
		}
		out = append(out, jacoSubAlignment(strings.ToUpper(text[:size]))...)
		text = strings.TrimLeft(text[size:], spaces)
	}
	for text != "" && text[0] != '\n' {
		if rest, continues := strings.CutPrefix(text, "\\\n"); continues {
			text = strings.TrimLeft(rest, spaces)
			continue
		}
		known := false
		for _, c := range jacoSubCodes {
			var rest string
			if rest, known = strings.CutPrefix(text, c.code); !known {
				continue
			}
			if text = rest; c.hasName && text != "" {
				text = text[1:]
			}
			if out = append(out, c.markup...); c.layout != "" {
				out = time.Now().AppendFormat(out, c.layout)
			}
			break
		}
		if !known {
			out, text = append(out, text[0]), text[1:]
		}
	}
	return limit(out, largestJACOsub)
}

// jacoSubAlignment returns the markup for the position of a subtitle.
//
// Parameters:
//   - directives: the directives in capital letters.
func jacoSubAlignment(directives string) string {
	// find returns the position of the first name that the directives have.
	find := func(names ...string) (int, bool) {
		for i, name := range names {
			if strings.Contains(directives, name) {
				return i, true
			}
		}
		return 0, false
	}
	vertical, hasVertical := find("VB", "VM", "VT")
	horizontal, hasHorizontal := find("JC", "JL", "JR")
	if !hasVertical && !hasHorizontal {
		return ""
	}
	columns := [...]int{2, 1, 3} // The center, the left and the right.
	return fmt.Sprintf(`{\an%d}`, 3*vertical+columns[horizontal])
}
