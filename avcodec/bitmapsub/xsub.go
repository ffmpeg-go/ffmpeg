// XSUB decoder
// Copyright (c) 2007 Reimar Döffinger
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

// Ported to Go from libavcodec/xsubdec.c in FFmpeg 9.1.

package bitmapsub

import (
	"encoding/binary"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// xsubID is the name of the codec of the subtitles in DivX files.
const xsubID = "xsub"

func init() {
	registerDecoder(xsubID, "XSUB", xsubID, func(f format, _ *avutil.Options) (packetReader, error) { return &xsubDecoder{f}, nil })
}

// These are the sizes of the parts of a packet.
const (
	xsubTimesSize  = 27 // The size of the text with the times.
	xsubFieldsSize = 14 // The size of the seven numbers after the times.
	xsubColors     = 4
)

// These are the codes of the codec in a file.
const (
	xsubTag      = 'D' | 'X'<<8 | 'S'<<16 | 'B'<<24
	xsubAlphaTag = 'D' | 'X'<<8 | 'S'<<16 | 'A'<<24 // The colors have an alpha.
)

// xsubDecoder is the decoder for XSUB.
type xsubDecoder struct{ format }

// read implements [packetReader].
func (d *xsubDecoder) read(p *avcodec.Packet, start int64) (*avutil.Frame, error) {
	hasAlpha := d.stream.Tag == xsubAlphaTag
	data, paletteSize := p.Data, xsubColors*3
	if hasAlpha {
		paletteSize += xsubColors
	}
	if len(data) < xsubTimesSize+xsubFieldsSize+paletteSize {
		return nil, invalid("a subtitle with %d bytes", len(data))
	}
	if data[0] != '[' || data[13] != '-' || data[26] != ']' {
		return nil, invalid("the times of a subtitle")
	}
	// As in C, the function uses the time as microseconds and ignores the time base.
	origin := int64(0)
	if p.PTS != avutil.NoTimestamp {
		origin = avutil.RescaleTime(p.PTS, avutil.Microseconds, avutil.Rational{Num: 1, Den: 1000})
	}
	first, isFirst := readXSUBTime(data[1:], origin)
	last, isLast := readXSUBTime(data[14:], origin)
	if !isFirst || !isLast {
		return nil, invalid("the times of a subtitle")
	}

	data = data[xsubTimesSize:]
	field := func(i int) int { return int(binary.LittleEndian.Uint16(data[2*i:])) }
	region := avutil.SubtitleRegion{X: field(2), Y: field(3), Width: field(0), Height: field(1)}
	if err := avutil.CheckImageSize(region.Width, region.Height); err != nil {
		return nil, err
	}
	if data = data[xsubFieldsSize:]; len(data) < region.Height+3*xsubColors {
		return nil, invalid("an image with %d bytes", len(data))
	}
	region.Palette = make([]uint32, xsubColors)
	for i := range region.Palette {
		alpha := uint32(0xFF)
		if hasAlpha {
			alpha = uint32(data[3*xsubColors+i])
		} else if i == 0 {
			alpha = 0 // The first color is the background.
		}
		region.Palette[i] = alpha<<24 | uint32(data[3*i])<<16 | uint32(data[3*i+1])<<8 | uint32(data[3*i+2])
	}
	drawXSUB(&region, data[paletteSize:])
	return &avutil.Frame{PTS: start, Subtitle: &avutil.Subtitle{Start: first, End: last, Regions: []avutil.SubtitleRegion{region}}}, nil
}

// readXSUBTime reads a time with the format hh:mm:ss.mmm. The second result is false if the time is not correct.
//
// Parameters:
//   - text: the text.
//   - origin: the time of the packet in milliseconds. The result is relative to this time.
func readXSUBTime(text []byte, origin int64) (time uint32, ok bool) {
	if text[2] != ':' || text[5] != ':' || text[8] != '.' {
		return 0, false
	}
	milliseconds := int64(0)
	for _, digit := range []struct{ position, factor int }{{0, 10}, {1, 6}, {3, 10}, {4, 6}, {6, 10}, {7, 10}, {9, 10}, {10, 10}, {11, 1}} {
		c := text[digit.position] - '0'
		if c > 9 {
			return 0, false
		}
		milliseconds = (milliseconds + int64(c)) * int64(digit.factor)
	}
	milliseconds -= origin
	return uint32(milliseconds), milliseconds == int64(uint32(milliseconds))
}

// drawXSUB decodes the runs of an image. The even lines come first.
//
// Parameters:
//   - region: the region. It must have its size.
//   - data: the runs.
func drawXSUB(region *avutil.SubtitleRegion, data []byte) {
	width := region.Width
	region.Linesize, region.Pixels = width, make([]byte, width*region.Height)
	r := bitio.NewReader(data)
	for field := range 2 {
		for y := field; y < region.Height; y += 2 {
			for row := region.Pixels[y*width:][:width]; len(row) > 0; {
				// The number of zero bits before the length gives the size of the length.
				size := 14
				if first := r.Peek(8); first != 0 {
					size -= (bits.Len32(first) - 1) / 2 * 4
				}
				length := int(r.Bits(size))
				color := byte(r.Bits(2))
				if length == 0 || length > len(row) {
					length = len(row)
				}
				fill(row[:length], color)
				row = row[length:]
			}
			r.Align()
		}
	}
}

// fill sets all pixels to one color.
//
// Parameters:
//   - pixels: the pixels.
//   - color: the color.
func fill(pixels []byte, color byte) {
	for i := range pixels {
		pixels[i] = color
	}
}
