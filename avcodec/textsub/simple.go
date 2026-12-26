// Decoders for subtitles with simple markup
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

// Ported to Go from libavcodec/mpl2dec.c, libavcodec/realtextdec.c and libavcodec/subviewerdec.c in FFmpeg 9.1.

package textsub

import (
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
)

func init() {
	registerSimple("mpl2", "MPL2 subtitle", false, fromMPL2)
	registerSimple("realtext", "RealText subtitle", true, fromRealText)
	registerSimple("subviewer", "SubViewer subtitle", true, fromSubViewer)
}

// registerSimple adds a decoder whose packets contain only text.
//
// Parameters:
//   - name, longName: the names of the decoder. The codec has the same name.
//   - keepEmpty: a packet whose first byte is zero is a subtitle too.
//   - convert: the function that converts the text of a packet to the text of an event.
func registerSimple(name, longName string, keepEmpty bool, convert func(string) string) {
	registerDecoder(name, longName, avcodec.ID(name), func(p *avcodec.Packet) (text string, ok bool, err error) {
		if len(p.Data) == 0 || p.Data[0] == 0 && !keepEmpty {
			return "", false, nil
		}
		return convert(beforeZero(p.Data)), true, nil
	})
}

// lineBreak is the markup for the start of a new line in an event.
const lineBreak = `\N`

// spaces contains the characters that are white space.
const spaces = " \t\n\v\f\r"

// isSpace tells if a character is white space.
//
// Parameters:
//   - c: the character.
func isSpace(c byte) bool { return strings.IndexByte(spaces, c) >= 0 }

// limit returns the start of a text that is too long. FFmpeg uses buffers with a fixed size.
//
// Parameters:
//   - text: the text.
//   - size: the size of the buffer, which also has a zero byte.
func limit(text []byte, size int) string { return string(text[:min(len(text), size-1)]) }

// hasPrefixFold tells if a text starts with a prefix. The case is not important.
//
// Parameters:
//   - text: the text.
//   - prefix: the prefix.
func hasPrefixFold(text, prefix string) bool {
	return len(text) >= len(prefix) && strings.EqualFold(text[:len(prefix)], prefix)
}

// fromMPL2 converts the text of an MPL2 packet. The characters at the start of a line set the style of the line.
//
// Parameters:
//   - text: the text.
func fromMPL2(text string) string {
	styles := map[byte]string{'/': `{\i1}`, '\\': `{\b1}`, '_': `{\u1}`}
	var out []byte
	for line := range strings.SplitAfterSeq(strings.TrimPrefix(text, " "), "|") {
		hasStyle := false
		for line != "" && styles[line[0]] != "" {
			out = append(out, styles[line[0]]...)
			line, hasStyle = line[1:], true
		}
		line, isSplit := strings.CutSuffix(line, "|")
		for i := range len(line) {
			if c := line[i]; c != '\r' && c != '\n' {
				out = append(out, c)
			}
		}
		if isSplit {
			if hasStyle {
				out = append(out, `{\r}`...)
			}
			out = append(out, lineBreak...)
		}
	}
	return string(out)
}

// fromRealText converts the text of a RealText packet. The function ignores all tags, but not those for a new line.
//
// Parameters:
//   - text: the text.
func fromRealText(text string) string {
	const largest = 4096
	var out []byte
	afterSpace := true
	for ; text != ""; text = text[1:] {
		c := text[0]
		if c == '<' {
			end := strings.IndexByte(text, '>')
			if end < 0 {
				break
			}
			if hasPrefixFold(text, "<br/>") || hasPrefixFold(text, "<br>") {
				out = append(out, lineBreak...)
			}
			text = text[end:]
			continue
		}
		isBlank := isSpace(c)
		if !isBlank {
			out = append(out, c)
		} else if !afterSpace {
			out = append(out, ' ')
		}
		afterSpace = isBlank
	}
	return limit(out, largest)
}

// fromSubViewer converts the text of a SubViewer packet.
//
// Parameters:
//   - text: the text.
func fromSubViewer(text string) string {
	text = strings.TrimSuffix(strings.ReplaceAll(text, "[br]", lineBreak), "\n")
	return strings.ReplaceAll(strings.ReplaceAll(text, "\n", lineBreak), "\r", "")
}
