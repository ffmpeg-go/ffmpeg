// Parts that the decoders for text subtitles with a layout have in common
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

// Package timedtext contains the decoders for text subtitles that have a layout: EBU STL, HDMV TextST, TTML and USF. FFmpeg
// does not have these decoders.
package timedtext

import (
	"fmt"
	"math"
	"strings"
	"unicode"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/ass"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// register adds a decoder for text subtitles.
//
// Parameters:
//   - id: the codec. It is also the name of the decoder.
//   - name: the long name.
//   - open: the function that makes the decoder. It gets the header of the script, which it can change.
func register(id avcodec.ID, name string, open func(stream *avcodec.Parameters, header *ass.Header) (reader, error)) {
	avcodec.RegisterDecoder(&avcodec.DecoderDescriptor{
		Descriptor: avcodec.Descriptor{Name: string(id), LongName: name, ID: id, Type: avcodec.Subtitle, Options: []string{ass.BitExact}},
		New: func(stream *avcodec.Parameters, options *avutil.Options) (avcodec.Decoder, error) {
			header := ass.NewHeader()
			r, err := open(stream, &header)
			if err != nil {
				return nil, err
			}
			d := &decoder{Format: ass.Format{Stream: *stream}, reader: r}
			d.Stream.SubtitleHeader = header.Text(options.Bool(ass.BitExact, false))
			return d, nil
		},
	})
}

// reader reads the packets of one format.
type reader interface {
	// read returns the subtitles of a packet.
	read(p *avcodec.Packet) ([]screen, error)
}

// screen contains the texts that are on the screen at the same time.
type screen struct {
	offset, duration int64 // The time after the packet and the duration, in milliseconds. A duration of zero is that of the packet.
	texts            []string
	forced           bool // Refer to [avutil.SubtitleRegion].
}

// decoder is a decoder for all formats.
type decoder struct {
	ass.Format
	reader
	order int // The position of the next event.
}

// Decode implements [avcodec.Decoder].
func (d *decoder) Decode(p *avcodec.Packet, emit func(*avutil.Frame) error) error {
	if p == nil {
		return nil
	}
	screens, err := d.read(p)
	if err != nil {
		return err
	}
	for _, s := range screens {
		if s.offset > math.MaxUint32 {
			continue
		}
		// Each text is a frame, because some encoders put the regions of a frame into one text without a line break.
		for _, text := range s.texts {
			f := ass.NewFrame(ass.Dialog(d.order, 0, "", "", text))
			d.order++
			f.Subtitle.Start, f.Subtitle.Regions[0].Forced = uint32(s.offset), s.forced
			if s.duration > 0 {
				f.Subtitle.End = uint32(min(s.offset+s.duration, math.MaxUint32-1))
			}
			if err := emit(f); err != nil {
				return err
			}
		}
	}
	return nil
}

// These are the positions of a text in its area. The order is that of the keys on a keyboard with numbers.
const (
	left = iota
	center
	right

	bottom = 0
	middle = 1
	top    = 2
)

// layout is the area on the screen for a text. The numbers refer to the size of the screen, which is 1.
type layout struct {
	horizontal, vertical int
	x, y, width, height  float64
	hasPosition          bool // The numbers are known. The usual area is the full screen.
}

// usualLayout is the layout of the usual style: the bottom of the screen, in the middle.
var usualLayout = layout{horizontal: center, vertical: bottom, width: 1, height: 1}

// markup returns the ASS markup for the layout. It is empty if the text is near its usual position. Thus the simple formats get
// no markup for the usual subtitles.
func (l layout) markup() string {
	alignment := 1 + l.horizontal + 3*l.vertical
	const nearCenter, nearBottom = 0.01, 0.9
	if l.hasPosition {
		x := l.x + float64(l.width*float64(l.horizontal)/2)
		y := l.y + float64(l.height*float64(top-l.vertical)/2)
		if alignment == ass.DefaultAlignment && math.Abs(x-0.5) < nearCenter && y > nearBottom && y <= 1 {
			return ""
		}
		return fmt.Sprintf(`{\an%d\pos(%.0f,%.0f)}`, alignment, x*ass.DefaultWidth, y*ass.DefaultHeight)
	}
	if alignment == ass.DefaultAlignment {
		return ""
	}
	return fmt.Sprintf(`{\an%d}`, alignment)
}

// lineHeight is the height of a line divided by the size of its characters, for the usual font. The size of a font in ASS is the
// height of a line.
const lineHeight = 1.15

// fontSize converts the size of characters to a size in ASS.
//
// Parameters:
//   - size: the size. It refers to the height of the screen, which is 1.
func fontSize(size float64) float64 { return size * lineHeight * ass.DefaultHeight }

// flow adds the text of a document with markup to an event. A sequence of spaces and line breaks becomes one space.
type flow struct {
	*ass.Text
	hasSpace  bool // There is a space before the next word.
	spaceLook ass.Look
}

// newFlow makes an empty text.
func newFlow() *flow { return &flow{Text: ass.NewText(ass.NewLook())} }

// newLine starts a new line.
func (f *flow) newLine() {
	f.NewLine()
	f.hasSpace = false
}

// add adds a text.
//
// Parameters:
//   - text: the text.
//   - look: its properties.
//   - keepSpaces: true if all spaces and line breaks are a part of the text.
func (f *flow) add(text string, look ass.Look, keepSpaces bool) {
	words := strings.FieldsFunc(text, isSpace)
	if !f.hasSpace && !keepSpaces && text != "" && isSpace(rune(text[0])) {
		f.hasSpace, f.spaceLook = true, look
	}
	if len(words) == 0 && !keepSpaces {
		return
	}
	if f.hasSpace && !f.AtLineStart() {
		f.Add(" ", f.spaceLook)
	}
	f.hasSpace = false
	if keepSpaces {
		f.Add(strings.ReplaceAll(text, "\r", ""), look)
		return
	}
	f.Add(strings.Join(words, " "), look)
	if isSpace(rune(text[len(text)-1])) {
		f.hasSpace, f.spaceLook = true, look
	}
}

// isSpace tells if a character is a space or a line break in a document. Other characters without ink are a part of the text.
//
// Parameters:
//   - c: the character.
func isSpace(c rune) bool {
	return c < unicode.MaxLatin1 && c != 0x85 && c != 0xA0 && unicode.IsSpace(c)
}

// parseColor reads a color of a document. The result is false if the text is not a color.
//
// Parameters:
//   - text: the color, such as "red", "#FF0000", "#FF0000FF" or "rgba(255,0,0,255)".
func parseColor(text string) (uint32, bool) {
	text = strings.ToLower(strings.TrimSpace(text))
	if _, values, ok := strings.Cut(text, "("); ok && strings.HasPrefix(text, "rgb") {
		c := [4]uint8{3: 255}
		parts := strings.Split(strings.TrimSuffix(values, ")"), ",")
		if len(parts) < 3 || len(parts) > 4 {
			return 0, false
		}
		for i, part := range parts {
			if _, err := fmt.Sscan(part, &c[i]); err != nil {
				return 0, false
			}
		}
		return ass.Color(c[0], c[1], c[2], c[3]), true
	}
	if text == "transparent" {
		return ass.Color(0, 0, 0, 0), true
	}
	if !strings.HasPrefix(text, "#") && strings.TrimLeft(text, "abcdefghijklmnopqrstuvwxyz") != "" {
		return 0, false
	}
	c, err := avutil.ParseColor(text)
	if err != nil || text == "random" || text == "bikeshed" {
		return 0, false
	}
	return ass.Color(c[0], c[1], c[2], c[3]), true
}
