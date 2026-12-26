// Decoder for SAMI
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

// Ported to Go from libavcodec/samidec.c in FFmpeg 9.1.

package textsub

import (
	"fmt"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/ass"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	avcodec.RegisterDecoder(&avcodec.DecoderDescriptor{
		Descriptor: describe("sami", "SAMI subtitle", "sami"),
		New: func(stream *avcodec.Parameters, options *avutil.Options) (avcodec.Decoder, error) {
			return ass.NewDecoder(stream, options, new(samiReader).convert), nil
		},
	})
}

// largestSAMI is the size of the buffers in FFmpeg.
const largestSAMI = 2048

// errEmptySAMI is the error for a packet that only removes the last subtitle from the screen.
var errEmptySAMI = fmt.Errorf("sami: the packet has no text: %w", avutil.ErrInvalidData)

// samiReader converts SAMI packets.
type samiReader struct {
	source string // The name of the last speaker.
}

// convert is the [ass.Converter] for SAMI.
//
// Parameters:
//   - p: the packet.
func (r *samiReader) convert(p *avcodec.Packet) (text string, ok bool, err error) {
	if len(p.Data) == 0 {
		return "", false, nil
	}
	rest := beforeZero(p.Data)
	content := ""
	for {
		var tag string
		var found bool
		if tag, rest, found = cutParagraph(rest); !found {
			break
		}
		if content != "" {
			content += lineBreak
		}
		if strings.HasPrefix(strings.TrimLeft(rest, spaces), "&nbsp;") {
			if isSource(tag) {
				r.source = ""
			}
			return "", false, errEmptySAMI
		}
		var paragraph string
		paragraph, rest = samiParagraph(strings.TrimLeft(rest, spaces))
		if isSource(tag) {
			r.source = limit([]byte(paragraph), largestSAMI)
		} else {
			content += paragraph
		}
	}
	if r.source != "" {
		text = `{\i1}` + limit([]byte(fromHTML(r.source, "")), largestSAMI) + `{\i0}` + lineBreak
	}
	text += limit([]byte(fromHTML(limit([]byte(content), largestSAMI), "")), largestSAMI)
	return limit([]byte(text), largestSAMI), true, nil
}

// isSource tells if a paragraph contains the name of the speaker.
//
// Parameters:
//   - tag: the tag of the paragraph.
func isSource(tag string) bool {
	tag = strings.ToUpper(tag)
	return strings.Contains(tag, "ID=SOURCE") || strings.Contains(tag, `ID="SOURCE"`)
}

// isParagraph tells if a text starts with the tag of a paragraph.
//
// Parameters:
//   - text: the text.
func isParagraph(text string) bool {
	return len(text) > 2 && text[0] == '<' && text[1]|0x20 == 'p' && (text[2] == '>' || isSpace(text[2]))
}

// cutParagraph finds the next paragraph. It returns the tag and the text after the tag.
//
// Parameters:
//   - text: the text.
func cutParagraph(text string) (tag, rest string, found bool) {
	for i := range len(text) {
		if isParagraph(text[i:]) {
			return strings.Cut(text[i:], ">")
		}
	}
	return "", "", false
}

// samiParagraph returns the text of a paragraph, and the text after the paragraph. It converts only the tags for a new line.
//
// Parameters:
//   - text: the text after the tag of the paragraph.
func samiParagraph(text string) (paragraph, rest string) {
	var out []byte
	afterSpace := false
	for text != "" && !isParagraph(text) {
		if hasPrefixFold(text, "<BR") {
			out = append(out, lineBreak...)
			_, text, _ = strings.Cut(text, ">")
			continue
		}
		isBlank := isSpace(text[0])
		if !isBlank {
			out = append(out, text[0])
		} else if !afterSpace {
			out = append(out, ' ')
		}
		afterSpace, text = isBlank, text[1:]
	}
	return string(out), text
}
