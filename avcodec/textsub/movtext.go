// 3GPP Timed Text subtitle decoder
// Copyright (c) 2012 Philip Langdale <philipl@overt.org>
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

// Ported to Go from libavcodec/movtextdec.c in FFmpeg 9.1.

package textsub

import (
	"encoding/binary"
	"fmt"
	"math"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/ass"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// movTextName and movTextLongName are the names of the decoder and the encoder.
const movTextName, movTextLongName = "mov_text", "3GPP Timed Text subtitle"

func init() {
	avcodec.RegisterDecoder(&avcodec.DecoderDescriptor{
		Descriptor: describe(movTextName, movTextLongName, avcodec.MovText, "width", "height"),
		New: func(stream *avcodec.Parameters, options *avutil.Options) (avcodec.Decoder, error) {
			var d movTextDecoder
			decoder := ass.NewDecoder(stream, options, d.convert)
			width, height := options.Int("width", 0, 0, math.MaxInt32), options.Int("height", 0, 0, math.MaxInt32)
			if h, ok := d.readHeader(stream.Extradata); ok {
				if width != 0 && height != 0 {
					h.Width, h.Height = width, height
				}
				decoder.Stream.SubtitleHeader = h.Text(options.Bool(ass.BitExact, false))
			}
			return decoder, nil
		},
	})
}

// These are the bits for the properties of a style.
const (
	movTextBold = 1 << iota
	movTextItalic
	movTextUnderline
)

// movTextStyle is the look of a part of a text.
type movTextStyle struct {
	font  uint16 // The number of the font in the table of the stream.
	flags uint8
	size  uint8
	color uint32 // It has the bits, from the highest: red, green, blue and opacity.
}

const (
	movTextStyleSize = 8                    // The size of a [movTextStyle] in a file.
	movTextRangeSize = 4 + movTextStyleSize // The size of a [movTextRange] in a file.
)

// readMovTextStyle reads a style.
//
// Parameters:
//   - data: the data. It must have [movTextStyleSize] bytes or more.
func readMovTextStyle(data []byte) movTextStyle {
	return movTextStyle{
		font: binary.BigEndian.Uint16(data), flags: data[2] & (movTextBold | movTextItalic | movTextUnderline), size: data[3],
		color: binary.BigEndian.Uint32(data[4:]),
	}
}

// has reports if a property is on.
//
// Parameters:
//   - flag: the bit of the property.
func (s movTextStyle) has(flag uint8) bool { return s.flags&flag != 0 }

// scriptColor converts a color to that of a script.
//
// Parameters:
//   - color: the color. Refer to [movTextStyle].
func scriptColor(color uint32) uint32 { return ^color<<24 | swapColor(color>>8) }

// movTextRange is a style for the characters from start until before end.
type movTextRange struct {
	start, end uint16
	movTextStyle
}

// movTextFont is an entry in the table of fonts.
type movTextFont struct {
	number uint16
	name   string
}

// movTextDecoder converts packets of 3GPP Timed Text.
type movTextDecoder struct {
	usual movTextStyle
	fonts []movTextFont
}

// movTextAlignments has the number of a position on the screen for each vertical alignment and horizontal alignment. The order is
// the start, the middle and the end.
var movTextAlignments = [3][3]int{{7, 8, 9}, {4, 5, 6}, {1, 2, 3}}

// readHeader reads the header of the stream. The second result is false if the header is not correct.
//
// Parameters:
//   - data: the header.
func (d *movTextDecoder) readHeader(data []byte) (h ass.Header, ok bool) {
	const (
		styleStart = 22
		fontsStart = 40
	)
	if len(data) < fontsStart {
		return h, false
	}
	d.usual = readMovTextStyle(data[styleStart:])
	h = ass.NewHeader()
	// The value 255 is -1, which is the end of the line or the screen.
	horizontal, vertical := data[4]+1, data[5]+1
	h.Alignment = 0
	if horizontal <= 2 && vertical <= 2 {
		h.Alignment = movTextAlignments[(vertical+2)%3][(horizontal+2)%3]
	}
	h.FontSize = int(d.usual.size)
	h.Primary = scriptColor(d.usual.color)
	h.Secondary = h.Primary
	h.Outline = scriptColor(binary.BigEndian.Uint32(data[6:]))
	h.Back = h.Outline
	h.Bold, h.Italic, h.Underline = d.usual.has(movTextBold), d.usual.has(movTextItalic), d.usual.has(movTextUnderline)
	fonts, ok := readMovTextFonts(data[fontsStart:], int(binary.BigEndian.Uint16(data[fontsStart-2:])))
	if !ok {
		return h, false
	}
	d.fonts = fonts
	for _, f := range fonts {
		if f.number == d.usual.font {
			h.Font = f.name
		}
	}
	return h, true
}

// readMovTextFonts reads the table of fonts. The second result is false if the table is not complete.
//
// Parameters:
//   - data: the entries.
//   - count: the number of entries.
func readMovTextFonts(data []byte, count int) (fonts []movTextFont, ok bool) {
	const entrySize = 3 // The size without the name.
	for range count {
		if len(data) < entrySize || len(data)-entrySize < int(data[2]) {
			return nil, false
		}
		size := entrySize + int(data[2])
		fonts = append(fonts, movTextFont{binary.BigEndian.Uint16(data), beforeZero(data[entrySize:size])})
		data = data[size:]
	}
	return fonts, true
}

// movTextBoxes contains the data after a text that changes its look.
type movTextBoxes struct {
	ranges         []movTextRange
	highlight      []byte // The positions of the first character and the character after the last one.
	highlightColor []byte // The parts red, green, blue and opacity.
	wrap           []byte // One byte, which is 1 if a player can divide a line.
}

// readBoxes reads the data after a text.
//
// Parameters:
//   - data: the data.
func (d *movTextDecoder) readBoxes(data []byte) (b movTextBoxes, err error) {
	for len(data) >= 8 {
		size, kind, start := uint64(binary.BigEndian.Uint32(data)), string(data[4:8]), 8
		if size == 1 {
			if len(data) < 16 {
				break
			}
			size, start = binary.BigEndian.Uint64(data[8:]), 16
		}
		if size < uint64(start) {
			return b, fmt.Errorf("the size of a box is not correct: %w", avutil.ErrInvalidData)
		}
		if size > uint64(len(data)) {
			break
		}
		contents := data[start:size]
		data = data[size:]
		switch {
		case kind == "styl" && len(contents) >= 2:
			if count := int(binary.BigEndian.Uint16(contents)); len(contents)-2 >= count*movTextRangeSize {
				b.ranges = d.readRanges(contents[2:][:count*movTextRangeSize])
			}
		case kind == "hlit" && len(contents) >= 4:
			b.highlight = contents
		case kind == "hclr" && len(contents) >= 4:
			b.highlightColor = contents
		case kind == "twrp" && len(contents) >= 1:
			b.wrap = contents
		}
	}
	return b, nil
}

// readRanges reads the styles for parts of a text. The function ignores those that have no effect, and connects those that are
// equal. The result is empty if the styles are not in the order of the text.
//
// Parameters:
//   - data: the records.
func (d *movTextDecoder) readRanges(data []byte) (ranges []movTextRange) {
	for ; len(data) > 0; data = data[movTextRangeSize:] {
		r := movTextRange{binary.BigEndian.Uint16(data), binary.BigEndian.Uint16(data[2:]), readMovTextStyle(data[4:])}
		var last *movTextRange
		if len(ranges) > 0 {
			last = &ranges[len(ranges)-1]
		}
		switch {
		case r.end < r.start || last != nil && r.start < last.end:
			return nil
		case r.start == r.end || r.movTextStyle == d.usual:
		case last != nil && r.start == last.end && r.movTextStyle == last.movTextStyle:
			last.end = r.end
		default:
			ranges = append(ranges, r)
		}
	}
	return ranges
}

// convert is the [ass.Converter] of the decoder.
func (d *movTextDecoder) convert(p *avcodec.Packet) (text string, ok bool, err error) {
	data := p.Data
	if len(data) < 2 {
		return "", false, avutil.ErrInvalidData
	}
	size := int(binary.BigEndian.Uint16(data))
	if data = data[2:]; len(data) == 0 {
		if size != 0 {
			return "", false, avutil.ErrInvalidData
		}
		return "", false, nil // The packet only shows that the last text ends.
	}
	size = min(size, len(data))
	boxes, err := d.readBoxes(data[size:])
	if err != nil {
		return "", false, err
	}
	return beforeZero(d.addMarkup(data[:size], &boxes)), true, nil
}

// addMarkup returns a text with its markup.
//
// Parameters:
//   - text: the text.
//   - b: the changes of the look.
func (d *movTextDecoder) addMarkup(text []byte, b *movTextBoxes) (out []byte) {
	if len(text) > 0 && b.wrap != nil {
		style := 2
		if b.wrap[0] == 1 {
			style = 1
		}
		out = fmt.Appendf(out, `{\q%d}`, style)
	}
	usual := swapColor(d.usual.color >> 8)
	color := usual // The color of the text at the present position.
	ranges := b.ranges
	for position := 0; len(text) > 0; position++ {
		if len(ranges) > 0 && position == int(ranges[0].end) {
			out = append(out, `{\r}`...)
			color, ranges = usual, ranges[1:]
		}
		if len(ranges) > 0 && position == int(ranges[0].start) {
			color = swapColor(ranges[0].color >> 8)
			out = d.appendStyle(out, ranges[0].movTextStyle)
		}
		if b.highlight != nil {
			if position == int(binary.BigEndian.Uint16(b.highlight)) {
				if c := b.highlightColor; c != nil {
					out = fmt.Appendf(out, `{\2c&H%02x%02x%02x&}`, c[2], c[1], c[0])
				} else {
					out = append(out, `{\1c&H000000&}{\2c&HFFFFFF&}`...)
				}
			}
			if position == int(binary.BigEndian.Uint16(b.highlight[2:])) {
				if b.highlightColor == nil {
					out = fmt.Appendf(out, `{\1c&H%X&}`, color)
				}
				out = fmt.Appendf(out, `{\2c&H%X&}`, usual)
			}
		}
		size := max(characterSize(text), 1)
		switch text[0] {
		case '\r':
		case '\n':
			out = append(out, lineBreak...)
		default:
			out = append(out, text[:size]...)
		}
		text = text[size:]
	}
	return out
}

// appendStyle adds the codes for the properties of a style that are different from those of the usual style.
//
// Parameters:
//   - out: the text to extend.
//   - s: the style.
func (d *movTextDecoder) appendStyle(out []byte, s movTextStyle) []byte {
	for i, letter := range "biu" {
		if flag := uint8(1) << i; (s.flags^d.usual.flags)&flag != 0 {
			out = fmt.Appendf(out, `{\%c%d}`, letter, s.flags>>i&1)
		}
	}
	if s.size != d.usual.size {
		out = fmt.Appendf(out, `{\fs%d}`, s.size)
	}
	if s.font != d.usual.font {
		for _, f := range d.fonts {
			if f.number == s.font {
				out = fmt.Appendf(out, `{\fn%s}`, f.name)
			}
		}
	}
	if color := s.color >> 8; color != d.usual.color>>8 {
		out = fmt.Appendf(out, `{\1c&H%X&}`, swapColor(color))
	}
	if opacity := uint8(s.color); opacity != uint8(d.usual.color) {
		out = fmt.Appendf(out, `{\1a&H%02X&}`, 255-opacity)
	}
	return out
}

// characterSize returns the number of bytes of the first character, or zero if the character is not correct. As in C, a character
// can have more than four bytes.
//
// Parameters:
//   - text: the text in UTF-8. It must not be empty.
func characterSize(text []byte) int {
	first := text[0]
	if first < 0x80 {
		return 1
	}
	if first < 0xC0 || first >= 0xFE {
		return 0
	}
	size := bits.LeadingZeros8(^first)
	if size > len(text) {
		return 0
	}
	for _, c := range text[1:size] {
		if c&0xC0 != 0x80 {
			return 0
		}
	}
	return size
}
