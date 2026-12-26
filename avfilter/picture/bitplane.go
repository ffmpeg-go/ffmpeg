// filter that measures the noise in one bit of the values
// Copyright (c) 2016 Paul B Mahol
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

// Ported to Go from libavfilter/vf_bitplanenoise.c in FFmpeg 9.1.

package picture

import (
	"fmt"
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "bitplanenoise", Description: "Measure bit plane noise.", Options: []string{"bitplane", "filter"},
		Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads, Timeline: avfilter.GenericTimeline,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			return &bitNoise{
				FormatFilter: pixels.NewFormatFilter(c, "yuv444p yuv422p yuv420p yuv411p yuv440p yuvj422p yuvj444p yuvj420p yuvj411p yuvj440p "+
					pixels.YUVFormats16+"gbrp gbrp9 gbrp10 gbrp12 gbrp14 gbrp16 "+pixels.GrayFormats),
				bit: o.Int("bitplane", 1, 1, 16), draws: o.Bool("filter", false),
			}, nil
		},
	})
}

// bitNoise compares one bit of each value with the same bit of three values near it. The bit is regular if a minimum of two are equal.
// If one half of the bits are regular, the plane has only noise in this bit.
type bitNoise struct {
	pixels.FormatFilter
	bit   int  // The number of the bit. The least significant bit has the number 1.
	draws bool // Show the regular bits as white pixels.
}

// FilterFrame implements [avfilter.FrameFilter].
func (b *bitNoise) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	if b.draws {
		return pixels.Draw(b.Context, frame, func(out *avutil.Frame) { b.measure(frame, out) })
	}
	b.measure(frame, frame)
	return b.Context.Outputs[0].Push(frame)
}

// measure puts the results in the metadata of a frame.
//
// Parameters:
//   - in: the picture.
//   - out: receives the metadata. If it is not the input, it also receives the regular bits.
func (b *bitNoise) measure(in, out *avutil.Frame) {
	d := in.PixelFormat.Descriptor()
	for plane := range d.Planes() {
		width, height := pixels.PlaneSize(in, plane)
		var count int
		if d.Component[0].Depth > 8 {
			count = findRegularBits[uint16](in, out, plane, b.bit-1, 1<<d.Component[0].Depth-1)
		} else {
			count = findRegularBits[uint8](in, out, plane, b.bit-1, 255)
		}
		part := float32(count) / float32(width*height)
		out.Metadata.Set(fmt.Sprintf("lavfi.bitplanenoise.%d.%d", plane, b.bit), fmt.Sprintf("%f", 1-2*math.Abs(float64(part)-0.5)))
	}
}

// findRegularBits examines a plane and returns the number of regular bits.
//
// Parameters:
//   - in: the picture.
//   - out: receives white pixels for the regular bits, unless it is the input.
//   - plane: the index of the plane.
//   - bit: the number of the bit. The least significant bit has the number 0.
//   - white: the largest value.
func findRegularBits[T uint8 | uint16](in, out *avutil.Frame, plane, bit int, white T) (count int) {
	width, height := pixels.PlaneSize(in, plane)
	mask := 1 << bit
	for y := range height {
		row := pixels.PlaneRow[T](in, plane, y, width)
		near := row // The row below. The last row uses the row above.
		if y+1 < height {
			near = pixels.PlaneRow[T](in, plane, y+1, width)
		} else if y > 0 {
			near = pixels.PlaneRow[T](in, plane, y-1, width)
		}
		var dst []T
		if out != in {
			dst = pixels.PlaneRow[T](out, plane, y, width)
		}
		// check compares a value with two values and with the value at the same position in the near row.
		check := func(x int, first, second T) {
			a, b, c := row[x]^first, row[x]^second, row[x]^near[x]
			regular := 0
			if int(a&b|a&c|b&c)&mask == 0 {
				regular = 1
			}
			count += regular
			if dst != nil {
				dst[x] = white * T(regular)
			}
		}
		last := width - 1
		check(0, row[min(1, last)], near[min(1, last)])
		for x := 1; x < last; x++ {
			check(x, row[x-1], row[x+1])
		}
		if last > 0 {
			check(last, row[last-1], near[last-1])
		}
	}
	return count
}
