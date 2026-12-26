// Decoder for MicroDVD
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

// Ported to Go from libavcodec/microdvddec.c in FFmpeg 9.1.

package textsub

import (
	"fmt"
	"slices"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/ass"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/cscan"
)

func init() {
	avcodec.RegisterDecoder(&avcodec.DecoderDescriptor{
		Descriptor: describe("microdvd", "MicroDVD subtitle", "microdvd"),
		New: func(stream *avcodec.Parameters, options *avutil.Options) (avcodec.Decoder, error) {
			d := ass.NewDecoder(stream, options, convertMicroDVD)
			d.Stream.SubtitleHeader = microDVDHeader(stream.Extradata).Text(options.Bool(ass.BitExact, false))
			return d, nil
		},
	})
}

const (
	largestMicroDVD = 2048
	longestStyle    = 256
)

// microDVDStyles lists the letters of the styles: italic, bold, underline and a line through the text. ASS uses the same letters.
const microDVDStyles = "ibus"

// persistence tells how long a tag has an effect.
type persistence int

const (
	oneLine  persistence = iota
	allLines             // The decoder did not write the markup yet.
	written              // The markup is in the text. It stays there for all lines.
)

// microDVDTag is one tag, such as "{y:i,b}".
type microDVDTag struct {
	key         byte // One of the characters of microDVDTags, or zero if there is no tag.
	persistence persistence
	value       uint32
	second      uint32 // The vertical coordinate for a position.
	text        string
}

// microDVDTags gives the keys of the tags in the order in which the decoder writes them: the color, the font, the size, the
// character set, the style of one line, the style of all lines, the alignment and the position.
const microDVDTags = "cfshyYpo"

// tagSet has the last tag for each key.
type tagSet [len(microDVDTags)]microDVDTag

// set replaces a tag.
//
// Parameters:
//   - tag: the tag.
func (t *tagSet) set(tag microDVDTag) { t[strings.IndexByte(microDVDTags, tag.key)] = tag }

// cutSlash reads a slash at the start of a line, which selects italic text. It returns the text after the slash.
//
// Parameters:
//   - text: the text.
func (t *tagSet) cutSlash(text string) string {
	rest, found := strings.CutPrefix(text, "/")
	if found {
		tag := t[strings.IndexByte(microDVDTags, 'y')]
		tag.key = 'y'
		tag.value |= 1 << strings.IndexByte(microDVDStyles, 'i')
		t.set(tag)
	}
	return rest
}

// read reads the tags at the start of a line. It returns the text after them.
//
// Parameters:
//   - text: the line.
func (t *tagSet) read(text string) string {
	text = t.cutSlash(text)
	for len(text) > 2 && text[0] == '{' && text[2] == ':' {
		tag, rest, ok := readMicroDVDTag(text)
		if !ok {
			return text
		}
		t.set(tag)
		text = rest
	}
	return t.cutSlash(text)
}

// readMicroDVDTag reads one tag. The result ok is false if the tag is not known or not correct. Then it is a part of the text.
//
// Parameters:
//   - text: the text from the start of the tag.
func readMicroDVDTag(text string) (tag microDVDTag, rest string, ok bool) {
	kind, value := text[1], text[3:]
	tag.key = kind | 0x20
	if kind != tag.key || kind == 'o' {
		tag.persistence = allLines
	}
	switch kind {
	case 'Y', 'y':
		tag.key = kind
		size := 0
		for size < len(value) && value[size] != '}' && size < longestStyle-3 {
			if style := strings.IndexByte(microDVDStyles, value[size]); style >= 0 {
				tag.value |= 1 << style
			}
			size++
		}
		value = value[size:]
	case 'C', 'c':
		var color int64
		color, value = cutHexadecimal(strings.TrimLeft(value, "$#"))
		tag.value = uint32(color) & 0xFFFFFF
	case 'S', 's':
		tag.value, value = cutNumber(value)
	case 'F', 'f', 'H': // The decoder ignores the character set.
		size := strings.IndexByte(value, '}')
		if size < 0 {
			return tag, "", false
		}
		tag.text, value = value[:size], value[size:]
	case 'P':
		if value == "" {
			return tag, "", false
		}
		if value[0] == '1' {
			tag.value = 1
		}
		value = value[1:]
	case 'o':
		tag.value, value = cutNumber(value)
		if value, ok = strings.CutPrefix(value, ","); !ok {
			return tag, "", false
		}
		tag.second, value = cutNumber(value)
	default:
		return tag, "", false
	}
	rest, ok = strings.CutPrefix(value, "}")
	return tag, rest, ok
}

// cutNumber reads a decimal number and returns the text after it. The number is zero if there is no number.
//
// Parameters:
//   - text: the text.
func cutNumber(text string) (value uint32, rest string) {
	number, rest, _ := cscan.Cut(text)
	return uint32(number), rest
}

// cutHexadecimal is similar to cutNumber, but for hexadecimal numbers.
//
// Parameters:
//   - text: the text.
func cutHexadecimal(text string) (value int64, rest string) {
	trimmed := strings.TrimLeft(text, spaces)
	value, size := cscan.Integer(trimmed, 16)
	if size == 0 {
		return 0, text
	}
	return value, trimmed[size:]
}

// open returns the markup for the start of a line.
func (t *tagSet) open() (markup []byte) {
	for i := range t {
		tag := &t[i]
		if tag.persistence == written {
			continue
		}
		switch tag.key {
		case 'Y', 'y':
			for style := range len(microDVDStyles) {
				if tag.value&(1<<style) != 0 {
					markup = fmt.Appendf(markup, `{\%c1}`, microDVDStyles[style])
				}
			}
		case 'c':
			markup = fmt.Appendf(markup, `{\c&H%06X&}`, tag.value)
		case 'f':
			markup = fmt.Appendf(markup, `{\fn%s}`, tag.text)
		case 's':
			markup = fmt.Appendf(markup, `{\fs%d}`, int32(tag.value))
		case 'p':
			if tag.value == 0 {
				markup = append(markup, `{\an8}`...)
			}
		case 'o':
			markup = fmt.Appendf(markup, `{\pos(%d,%d)}`, int32(tag.value), int32(tag.second))
		}
		if tag.persistence == allLines {
			tag.persistence = written
		}
	}
	return markup
}

// close returns the markup for the end of a line, and removes the tags that have an effect only on one line.
func (t *tagSet) close() (markup []byte) {
	for i, tag := range slices.Backward(t[:]) {
		if tag.persistence != oneLine {
			continue
		}
		switch tag.key {
		case 'y':
			for style := len(microDVDStyles) - 1; style >= 0; style-- {
				if tag.value&(1<<style) != 0 {
					markup = fmt.Appendf(markup, `{\%c0}`, microDVDStyles[style])
				}
			}
		case 'c':
			markup = append(markup, `{\c}`...)
		case 'f':
			markup = append(markup, `{\fn}`...)
		case 's':
			markup = append(markup, `{\fs}`...)
		}
		t[i].key = 0
	}
	return markup
}

// convertMicroDVD is the [ass.Converter] for MicroDVD.
//
// Parameters:
//   - p: the packet.
func convertMicroDVD(p *avcodec.Packet) (text string, ok bool, err error) {
	var tags tagSet
	var out []byte
	for rest, isSplit := beforeZero(p.Data), false; rest != ""; {
		var line string
		line, rest, isSplit = strings.Cut(tags.read(rest), "|")
		out = append(append(out, tags.open()...), line...)
		if isSplit {
			out = append(append(out, tags.close()...), lineBreak...)
		}
	}
	return limit(out, largestMicroDVD), len(out) > 0, nil
}

// microDVDHeader returns the header of the script. The usual style comes from the tags in the header of the file.
//
// Parameters:
//   - extradata: the tags.
func microDVDHeader(extradata []byte) ass.Header {
	h := ass.NewHeader()
	var tags tagSet
	tags.read(beforeZero(extradata))
	for _, tag := range tags {
		switch tag.key {
		case 'y', 'Y':
			h.Italic = h.Italic || tag.value&1 != 0
			h.Bold = h.Bold || tag.value&2 != 0
			h.Underline = h.Underline || tag.value&4 != 0
		case 'c':
			h.Primary, h.Secondary = tag.value, tag.value
		case 's':
			h.FontSize = int(int32(tag.value))
		case 'p':
			h.Alignment = 8 // The top of the screen, in the middle.
		case 'f':
			h.Font = tag.text
		}
	}
	return h
}
