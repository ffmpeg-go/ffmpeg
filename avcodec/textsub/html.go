// Text with HTML markup in subtitles
// Copyright (c) 2010 Aurelien Jacobs <aurel@gnuage.org>
// Copyright (c) 2017 Clément Bœsch <u@pkh.me>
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

// Ported to Go from libavcodec/htmlsubtitles.c in FFmpeg 9.1.

package textsub

import (
	"fmt"
	"strings"

	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/cscan"
)

const (
	maxTagSize  = 127 // The longest tag, without its brackets.
	maxFontTags = 15  // The largest number of open tags for the font.
	maxFaceSize = 127
)

// fontTag is the state that a tag for the font sets.
type fontTag struct {
	face     string
	size     int
	color    uint32 // The bits are, from the highest: blue, green and red.
	hasColor bool
}

// markup converts text with HTML markup to ASS markup.
//
// FFmpeg keeps a stack only for the font. All other tags turn a property on or off, thus incorrectly nested tags such as
// <b> a <i> b </b> c </i> have the correct effect.
type markup struct {
	out          []byte
	fonts        []fontTag // The open tags for the font. The first element is the state without a tag.
	alignments   int       // The number of codes for the position.
	missingBrace bool      // A block of codes has no end.
}

// fromHTML converts text with HTML markup to the text of an ASS event.
//
// Parameters:
//   - text: the text.
//   - prefix: ASS markup for the start of the event.
func fromHTML(text, prefix string) string {
	m := markup{out: append(make([]byte, 0, len(prefix)+len(text)+16), prefix...), fonts: make([]fontTag, 1, 4)}
	atStart := true // There is only white space before this character in the line.
	for i := 0; i < len(text); i++ {
		switch c := text[i]; c {
		case '\r':
		case '\n':
			if atStart {
				return m.finish()
			}
			m.trimSpaces()
			m.out = append(m.out, `\N`...)
			atStart = true
		case ' ':
			if !atStart {
				m.out = append(m.out, c)
			}
		case '{':
			i += m.brace(text[i:])
		case '<':
			i += m.tag(text[i:])
		default:
			m.out = append(m.out, c)
		}
		if c := text[i]; c != ' ' && c != '\r' && c != '\n' {
			atStart = false
		}
	}
	return m.finish()
}

// trimSpaces removes the spaces at the end of the output.
func (m *markup) trimSpaces() {
	for len(m.out) > 0 && m.out[len(m.out)-1] == ' ' {
		m.out = m.out[:len(m.out)-1]
	}
}

// finish removes the line breaks and the spaces at the end, and returns the text.
func (m *markup) finish() string {
	for strings.HasSuffix(string(m.out[max(len(m.out)-2, 0):]), `\N`) {
		m.out = m.out[:len(m.out)-2]
	}
	m.trimSpaces()
	return string(m.out)
}

// brace reads a brace. The function removes blocks with ASS codes or MicroDVD codes, but it keeps the first code for the
// position, such as {\an8}.
//
// Parameters:
//   - text: the text from the brace.
//
// The result is the number of characters to skip.
func (m *markup) brace(text string) int {
	if strings.HasPrefix(text, `{\an`) && len(text) > 5 && isDigit(text[4]) && text[5] == '}' {
		m.alignments++
	}
	if !m.missingBrace && len(text) > 1 {
		isCode := m.alignments != 1 && text[1] == '\\' ||
			strings.IndexByte("CcFfoPSsYy", text[1]) >= 0 && len(text) > 2 && text[2] == ':'
		if isCode {
			if end := strings.IndexByte(text[2:], '}'); end >= 0 {
				return end + 2
			}
			m.missingBrace = true
		}
	}
	m.out = append(m.out, '{')
	return 0
}

// tag reads a tag. The function ignores a tag that it does not know, but it keeps text that is not a tag.
//
// Parameters:
//   - text: the text from the bracket.
//
// The result is the number of characters to skip.
func (m *markup) tag(text string) (skipped int) {
	// Some authors use two brackets as a quotation mark.
	probable := true
	for ; strings.HasPrefix(text[1:], "<"); text = text[1:] {
		m.out = append(m.out, '<')
		probable = false
		skipped++
	}
	body, isEnd := strings.CutPrefix(text[1:], "/")
	probable = probable || isEnd
	size := strings.IndexAny(body, "<>")
	if size < 0 || size > maxTagSize || body[size] == '<' {
		m.out = append(m.out, '<')
		return skipped
	}
	all := len(text) - len(body) + size // The position of the bracket at the end.
	name := strings.TrimLeft(body[:size], " ")
	if len(name) < size {
		probable = false
	}
	name, parameters, hasParameters := strings.Cut(name, " ")
	for i := range len(name) {
		probable = probable && isTagLetter(name[i])
	}
	lower := strings.ToLower(name)
	switch {
	case lower == "font":
		if isEnd && len(m.fonts) > 1 {
			m.closeFont()
		} else if !isEnd && len(m.fonts) <= maxFontTags {
			m.openFont(parameters, hasParameters)
		}
	case len(lower) == 1 && strings.Contains("bisu", lower):
		state := '1'
		if isEnd {
			state = '0'
		}
		m.out = fmt.Appendf(m.out, `{\%s%c}`, lower, state)
	case lower == "br" || lower == "br/":
		m.out = append(m.out, `\N`...)
	case !probable:
		m.out = append(m.out, '<')
		return skipped
	}
	return skipped + all
}

// openFont reads a tag that changes the font.
//
// Parameters:
//   - parameters: the text after the name of the tag.
//   - more: true if there is a space after the name.
func (m *markup) openFont(parameters string, more bool) {
	font := m.fonts[len(m.fonts)-1]
	for more {
		// value returns the value of a parameter. The result is false if the text has a different parameter.
		value := func(name string) (text string, quoted, found bool) {
			if len(parameters) < len(name) || !strings.EqualFold(parameters[:len(name)], name) {
				return "", false, false
			}
			text, quoted = strings.CutPrefix(parameters[len(name):], `"`)
			return text, quoted, true
		}
		if size, _, found := value("size="); found {
			parameters = size
			if cscan.Scan(size, "%u", &font.size) == 1 {
				m.out = fmt.Appendf(m.out, `{\fs%d}`, font.size)
			}
		} else if color, _, found := value("color="); found {
			parameters = color
			if number, ok := parseColor(color); ok {
				font.color, font.hasColor = number, true
				m.out = fmt.Appendf(m.out, `{\c&H%X&}`, number)
			}
		} else if face, quoted, found := value("face="); found {
			end := " "
			if quoted {
				end = `"`
			}
			size := strings.Index(face, end)
			if size < 0 {
				size = len(face)
			}
			parameters = face[size:]
			font.face = face[:min(size, maxFaceSize)]
			m.out = fmt.Appendf(m.out, `{\fn%s}`, font.face)
		}
		_, parameters, more = strings.Cut(parameters, " ")
	}
	m.fonts = append(m.fonts, font)
}

// closeFont goes back to the font before the last tag.
func (m *markup) closeFont() {
	old, font := m.fonts[len(m.fonts)-1], m.fonts[len(m.fonts)-2]
	m.fonts = m.fonts[:len(m.fonts)-1]
	if old.size != 0 && font.size == 0 {
		m.out = append(m.out, `{\fs}`...)
	} else if old.size != 0 && font.size != old.size {
		m.out = fmt.Appendf(m.out, `{\fs%d}`, int32(font.size))
	}
	if old.hasColor && !font.hasColor {
		m.out = append(m.out, `{\c}`...)
	} else if old.hasColor && font.color != old.color {
		m.out = fmt.Appendf(m.out, `{\c&H%X&}`, font.color)
	}
	if old.face != "" && font.face == "" {
		m.out = append(m.out, `{\fn}`...)
	} else if old.face != "" && font.face != old.face {
		m.out = fmt.Appendf(m.out, `{\fn%s}`, font.face)
	}
}

// parseColor reads a color, such as "#FF0000" or "red". The result has the bits, from the highest: blue, green and red.
//
// Parameters:
//   - text: the text from the start of the color.
func parseColor(text string) (color uint32, ok bool) {
	if digits := strings.TrimLeft(text, "#"); len(digits) < len(text) {
		text = "#" + digits
	}
	if end := strings.IndexAny(text, `" >`); end >= 0 {
		text = text[:end]
	}
	rgba, err := avutil.ParseColor(text)
	return uint32(rgba[0]) | uint32(rgba[1])<<8 | uint32(rgba[2])<<16, err == nil
}

// isDigit tells if a character is a digit.
//
// Parameters:
//   - c: the character.
func isDigit(c byte) bool { return c >= '0' && c <= '9' }

// isTagLetter tells if a character can be in the name of a tag.
//
// Parameters:
//   - c: the character.
func isTagLetter(c byte) bool {
	return isDigit(c) || c|0x20 >= 'a' && c|0x20 <= 'z' || c == '_' || c == '/'
}
