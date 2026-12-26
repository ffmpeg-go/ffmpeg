// Blur in one direction
// Copyright (c) 2021 Paul B Mahol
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

// Ported to Go from libavfilter/vf_dblur.c in FFmpeg 9.1.

package picture

import (
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/libm"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "dblur", Description: "Apply Directional Blur filter.", Options: []string{"angle", "radius", "planes"},
		Commands: avfilter.AllOptions,
		Inputs:   avfilter.VideoPads, Outputs: avfilter.VideoPads, Timeline: avfilter.GenericTimeline,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			d := newDirectionalBlur(float32(o.Float("angle", 45, 0, 360)), float32(o.Float("radius", 5, 0, 8192)))
			d.planeFilter = planeFilter{
				pixels.NewFormatFilter(c, withoutFormats(blurFormats, "yuv440p10")+" grayf32 gbrpf32 gbrapf32"), o.Int("planes", 15, 0, 15),
			}
			return d, nil
		},
	})
}

// directionalBlur is a recursive filter. Each value contains a part of the values that the filter calculated for the neighbors at the
// side, above, and diagonally above. A second pass goes from the bottom to the top.
type directionalBlur struct {
	planeFilter
	own, above, side, corner float32 // The factors for the value itself and for the three neighbors.
	backwards                bool    // The first pass goes from the right to the left.
	values                   []float32
}

// newDirectionalBlur calculates the factors.
//
// Parameters:
//   - angle: the direction in degrees.
//   - radius: the length of the blur.
func newDirectionalBlur(angle, radius float32) *directionalBlur {
	angle = float32(float64(angle) * math.Pi / 180)
	cos, sin := libm.Cos32(angle), libm.Sin32(angle)
	across, down := float32(cos*radius), float32(sin*radius)
	diagonal := float32(float32(float32(cos*sin)*radius) * radius)
	w1 := float32(math.Sqrt(float64(0.25 + float32(across*across))))
	w2 := float32(math.Sqrt(float64(0.25 + float32(down*down))))
	a0 := float32((w1+0.5)*(w2+0.5)) - max(diagonal, -diagonal)
	return &directionalBlur{
		own: 1 / a0, above: -(0.5 + w1 - a0) / a0, side: -(0.5 + w2 - a0) / a0, corner: -(a0 - w1 - w2) / a0, backwards: !(diagonal > 0),
	}
}

// FilterFrame implements [avfilter.FrameFilter].
func (d *directionalBlur) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	return pixels.Edit(d.Context, frame, func(frame *avutil.Frame) {
		d.each(frame, func(plane int) {
			switch depth := frame.PixelFormat.Descriptor().Component[0].Depth; {
			case depth <= 8:
				blurDirection[uint8](d, frame, plane, 255)
			case depth <= 16:
				blurDirection[uint16](d, frame, plane, float32(int(1)<<depth-1))
			default:
				blurDirection[float32](d, frame, plane, 0)
			}
		})
	})
}

// blurDirection changes a plane.
//
// Parameters:
//   - d: the filter.
//   - frame: the picture.
//   - plane: the index of the plane.
//   - limit: the largest value. Floating-point values have no limit.
func blurDirection[T pixels.Value](d *directionalBlur, frame *avutil.Frame, plane int, limit float32) {
	width, height := pixels.PlaneSize(frame, plane)
	d.values = d.values[:0]
	for y := range height {
		for _, v := range pixels.PlaneRow[T](frame, plane, y, width) {
			d.values = append(d.values, float32(v))
		}
	}
	row := func(y int) []float32 { return d.values[y*width:][:width] }
	for y := 1; y < height; y++ {
		d.blurRow(row(y), row(y-1), d.backwards)
	}
	for y := height - 2; y >= 0; y-- {
		d.blurRow(row(y), row(y+1), !d.backwards)
	}
	for y := range height {
		dst := pixels.PlaneRow[T](frame, plane, y, width)
		for x, v := range row(y) {
			if limit > 0 {
				v = min(max(float32(math.RoundToEven(float64(v))), 0), limit)
			}
			dst[x] = T(v)
		}
	}
}

// blurRow changes a row.
//
// Parameters:
//   - row: the row.
//   - previous: the row next to it, which is complete.
//   - backwards: go from the right to the left.
func (d *directionalBlur) blurRow(row, previous []float32, backwards bool) {
	own, above, side, corner := d.own, d.above, d.side, d.corner
	previous = previous[:len(row)]
	step, x := 1, 0
	if backwards {
		step, x = -1, len(row)-1
	}
	rest := float32(side*row[x]) + float32(corner*row[x])
	for ; x >= 0 && x < len(row); x += step {
		old := previous[x]
		v := float32(own*row[x]) + float32(above*old) + rest
		row[x] = v
		rest = float32(side*v) + float32(corner*old)
	}
}
