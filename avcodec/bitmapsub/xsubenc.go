// XSUB encoder
// Copyright (c) 2005 DivX, Inc.
// Copyright (c) 2009 Bjorn Axelsson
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

// Ported to Go from libavcodec/xsubenc.c in FFmpeg 9.1.

package bitmapsub

import (
	"encoding/binary"
	"fmt"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

func init() {
	registerEncoder(xsubID, "DivX subtitles (XSUB)", xsubID, func(stream *avcodec.Parameters, _ *avutil.Options) (packetWriter, error) {
		if stream.Tag == 0 {
			stream.Tag = xsubTag
		}
		stream.BitsPerCodedSample = 4
		return xsubEncoder{}, nil
	})
}

// xsubEncoder is the encoder for XSUB. It writes only the first image and the first four colors of a subtitle. The first color must
// be transparent.
type xsubEncoder struct{}

// write implements [packetWriter].
func (xsubEncoder) write(s *avutil.Subtitle, start int64) ([]byte, error) {
	r := &s.Regions[0]
	if len(r.Pixels) == 0 {
		return nil, errNoImage
	}
	first := uint64(start / 1000)
	out := []byte{'['}
	for i, time := range [2]uint64{first, first + uint64(s.End)} {
		if i == 1 {
			out = append(out, '-')
		}
		if time/3600000 > 99 {
			return nil, fmt.Errorf("the time %d ms is more than 100 hours", time)
		}
		out = fmt.Appendf(out, "%02d:%02d:%02d.%03d", time/3600000, time/60000%60, time/1000%60, time%1000)
	}
	out = append(out, ']')

	// The width and the height must be even.
	width, height := (r.Width+1)&^1, (r.Height+1)&^1
	for _, field := range [...]int{width, height, r.X, r.Y, r.X + width - 1, r.Y + height - 1} {
		out = binary.LittleEndian.AppendUint16(out, uint16(field))
	}
	sizeAt := len(out)
	out = append(out, 0, 0)
	for i := range xsubColors {
		color := colorAt(r.Palette, i)
		out = append(out, byte(color>>16), byte(color>>8), byte(color))
	}

	w := bitio.NewWriter(nil)
	for field := range 2 {
		for row := range fieldRows(r, field) {
			writeXSUBRow(&w, row)
		}
		if field == 0 {
			binary.LittleEndian.PutUint16(out[sizeAt:], uint16(w.Len()/8))
		}
	}
	if r.Height&1 != 0 {
		writeXSUBRun(&w, r.Width, 0)
	}
	return append(out, w.Bytes()...), nil
}

// writeXSUBRow writes a row. If the width of the image is odd, the function adds a transparent pixel.
//
// Parameters:
//   - w: the output.
//   - row: the pixels.
func writeXSUBRow(w *bitio.Writer, row []byte) {
	const mask = xsubColors - 1
	isOdd := len(row) & 1
	color := byte(0)
	for len(row) > 0 {
		color = row[0] & mask
		length := 1
		for length < len(row) && row[length]&mask == color {
			length++
		}
		if length == len(row) && color == 0 {
			writeXSUBRun(w, length+isOdd, color)
			break
		}
		length = min(length, xsubLongestRun)
		writeXSUBRun(w, length, color)
		row = row[length:]
	}
	if color != 0 && isOdd != 0 {
		writeXSUBRun(w, 1, 0)
	}
	w.Align()
}

// xsubLongestRun is the length of the longest run that does not go to the end of the row.
const xsubLongestRun = 255

// writeXSUBRun writes a run. A run that is too long continues until the end of the row.
//
// Parameters:
//   - w: the output.
//   - length: the number of pixels.
//   - color: the color.
func writeXSUBRun(w *bitio.Writer, length int, color byte) {
	if length > xsubLongestRun {
		w.Bits(14, 0)
	} else {
		w.Bits(2+(bits.Len(uint(length|1))-1)/2*4, uint32(length))
	}
	w.Bits(2, uint32(color))
}
