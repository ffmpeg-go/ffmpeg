// HDMV TextST decoder
// Copyright (C) 2013 Petri Hintukainen <phintuka@users.sourceforge.net>
// Copyright (C) 2017 Videolan Authors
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

// Ported to Go from modules/codec/textst.c in VLC 4.0 (development version), and from
// src/libbluray/decoders/textst_decode.c in libbluray 1.3.4.

package timedtext

import (
	"encoding/binary"
	"fmt"
	"math"
	"unicode/utf8"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/ass"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	register("hdmv_text_subtitle", "HDMV Text subtitle", newDiscReader)
}

// These are the segments of a Blu-ray text subtitle. A segment starts with its type and its size.
const (
	segmentStyle        = 0x81
	segmentPresentation = 0x82
	segmentHeaderSize   = 3

	discWidth, discHeight = 1920, 1080
)

// discReader reads HDMV TextST. The first segment contains the styles, and each other segment is a subtitle.
type discReader struct {
	palette [256]uint32
	styles  map[byte]discStyle
}

// discStyle is a style for the text of a region.
type discStyle struct {
	layout
	look ass.Look
	// These are the indexes of the colors. A subtitle can change the palette.
	color, outline byte
}

// newDiscReader makes the reader. Refer to [register].
func newDiscReader(stream *avcodec.Parameters, _ *ass.Header) (reader, error) {
	r := &discReader{styles: map[byte]discStyle{}}
	for i := range r.palette {
		r.palette[i] = ass.DefaultColor
	}
	if data := stream.Extradata; len(data) > segmentHeaderSize && data[0] == segmentStyle {
		if err := r.readStyles(&segment{data: data[segmentHeaderSize:]}); err != nil {
			return nil, err
		}
	}
	return r, nil
}

// segment reads the numbers of a segment.
type segment struct {
	data    []byte
	isShort bool // There are not enough bytes.
}

// bytes returns the next bytes. The result has the correct size also if there are not enough bytes.
//
// Parameters:
//   - size: the number of bytes.
func (s *segment) bytes(size int) []byte {
	if size > len(s.data) {
		s.isShort, s.data = true, nil
		return make([]byte, size)
	}
	result := s.data[:size]
	s.data = s.data[size:]
	return result
}

// byte returns the next byte.
func (s *segment) byte() byte { return s.bytes(1)[0] }

// number returns the next number with 16 bits.
func (s *segment) number() int { return int(binary.BigEndian.Uint16(s.bytes(2))) }

// time returns the next time in milliseconds.
func (s *segment) time() int64 {
	const clockRate = 90 // The number of units in one millisecond.
	return (int64(s.byte()&1)<<32 | int64(binary.BigEndian.Uint32(s.bytes(4)))) / clockRate
}

// err returns an error if there were not enough bytes.
func (s *segment) err() error {
	if s.isShort {
		return fmt.Errorf("the TextST segment is too small: %w", avutil.ErrInvalidData)
	}
	return nil
}

// readStyles reads the segment with the styles.
//
// Parameters:
//   - s: the segment after its header.
func (r *discReader) readStyles(s *segment) error {
	const userStyleSize = 15 // The user of a player can select such a style, which changes the position and the size.
	s.bytes(2)
	styles, userStyles := int(s.byte()), int(s.byte())
	for range styles {
		number := s.byte()
		x, y := s.number(), s.number()
		s.bytes(4) // The size of the region.
		s.bytes(2) // The color of the background.
		d := discStyle{look: ass.NewLook()}
		d.x, d.y = float64(x+s.number())/discWidth, float64(y+s.number())/discHeight
		d.width, d.height = float64(s.number())/discWidth, float64(s.number())/discHeight
		s.byte() // The direction of the text.
		d.horizontal = min(max(int(s.byte())-1, left), right)
		d.vertical = top - min(max(int(s.byte())-1, bottom), top)
		s.bytes(2) // The distance between the lines and the font.
		flags, size := s.byte(), s.byte()
		d.setFlags(flags)
		d.setSize(size)
		d.color, d.outline = s.byte(), s.byte()
		d.setBorder(s.byte())
		d.hasPosition = d.width > 0 && d.height > 0
		r.styles[number] = d
	}
	s.bytes(userStyles * userStyleSize)
	r.readPalette(s)
	return s.err()
}

// These are the flags of a font.
const (
	discBold = 1 << iota
	discItalic
	discOutline
)

// setFlags sets the properties that are on or off.
//
// Parameters:
//   - flags: the flags.
func (d *discStyle) setFlags(flags byte) {
	d.look.Bold, d.look.Italic = flags&discBold != 0, flags&discItalic != 0
	d.look.Border = 0
	if flags&discOutline != 0 {
		d.look.Border = 1
	}
}

// setSize sets the size of the characters.
//
// Parameters:
//   - size: the size in pixels.
func (d *discStyle) setSize(size byte) {
	if size > 0 {
		d.look.Size = int(math.Round(fontSize(float64(size) / discHeight)))
	}
}

// setBorder sets the width of the outline, if there is one.
//
// Parameters:
//   - width: 1 for a thin line, 2 for a medium line, or 3 for a thick line.
func (d *discStyle) setBorder(width byte) {
	if d.look.Border > 0 {
		d.look.Border = max(1, min(int(width), 3))
	}
}

// readPalette reads colors.
//
// Parameters:
//   - s: the segment.
func (r *discReader) readPalette(s *segment) {
	const entrySize = 5
	for entries := s.bytes(min(s.number(), len(s.data))); len(entries) >= entrySize; entries = entries[entrySize:] {
		// The color has the matrix and the range of high definition television (BT.709).
		y := float64(255.0 / 219 * (float64(entries[1]) - 16))
		cr, cb := float64(entries[2])-128, float64(entries[3])-128
		channel := func(value float64) uint8 { return uint8(math.Round(min(max(value, 0), 255))) }
		r.palette[entries[0]] = ass.Color(
			channel(y+float64(1.7927*cr)), channel(y-float64(0.2132*cb)-float64(0.5329*cr)), channel(y+float64(2.1124*cb)), entries[4])
	}
}

// read implements [reader].
func (r *discReader) read(p *avcodec.Packet) ([]screen, error) {
	const longestDuration = 1 << 31 // In milliseconds.
	s := &segment{data: p.Data}
	kind := s.byte()
	s.bytes(segmentHeaderSize - 1)
	switch kind {
	case segmentStyle:
		return nil, r.readStyles(s)
	case segmentPresentation:
	default:
		return nil, s.err() // The end of the subtitles.
	}
	start, end := s.time(), s.time()
	if s.byte()&0x80 != 0 {
		r.readPalette(s)
	}
	result := screen{duration: min(max(end-start, 0), longestDuration)}
	for range s.byte() {
		flags := s.byte()
		style, known := r.styles[s.byte()]
		if !known {
			style = discStyle{layout: usualLayout, look: ass.NewLook(), color: noColor, outline: noColor}
		}
		text := r.readText(style, s.bytes(min(s.number(), len(s.data))))
		result.forced = result.forced || flags&0x40 != 0
		if text != "" {
			result.texts = append(result.texts, style.markup()+text)
		}
	}
	return []screen{result}, s.err()
}

// noColor is the index of the color for the usual style. The last color of a palette is always transparent.
const noColor = 255

// These are the items in the text of a region.
const (
	discItem      = 0x1B // The start of each item.
	discText      = 1
	discStyleItem = 3
	discSize      = 4
	discColor     = 5
	discLine      = 0x0A
	discReset     = 0x0B
)

// readText reads the text of a region.
//
// Parameters:
//   - usual: the style of the region.
//   - data: the items.
func (r *discReader) readText(usual discStyle, data []byte) string {
	text := ass.NewText(ass.NewLook())
	style := usual
	for len(data) >= segmentHeaderSize {
		if data[0] != discItem {
			data = data[1:]
			continue
		}
		kind, size := data[1], int(data[2])
		data = data[segmentHeaderSize:]
		if size > len(data) {
			break
		}
		content := data[:size]
		data = data[size:]
		switch {
		case kind == discText && utf8.Valid(content):
			look := style.look
			if style.color != noColor {
				look.Color = r.palette[style.color]
			}
			if style.outline != noColor {
				look.Outline = r.palette[style.outline]
			}
			text.Add(string(content), look)
		case kind == discStyleItem && size >= 3:
			style.setFlags(content[0])
			style.outline = content[1]
			style.setBorder(content[2])
		case kind == discSize && size >= 1:
			style.setSize(content[0])
		case kind == discColor && size >= 1:
			style.color = content[0]
		case kind == discLine:
			text.NewLine()
		case kind == discReset:
			style = usual
		}
	}
	return text.String()
}
