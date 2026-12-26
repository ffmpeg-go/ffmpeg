// blur with a different radius for each pixel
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

// Ported to Go from libavfilter/vf_varblur.c in FFmpeg 9.1.

package picture

import (
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "varblur", Description: "Apply Variable Blur filter.", Timeline: avfilter.InternalTimeline,
		Commands: avfilter.Only("max_r", "min_r", "planes"),
		Options:  append([]string{"min_r", "max_r", "planes"}, avfilter.SyncOptionNames...),
		Inputs:   []avfilter.Pad{{Name: "default", Type: avutil.MediaVideo}, {Name: "radius", Type: avutil.MediaVideo}}, Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			least, most := o.Int("min_r", 0, 0, 254), o.Int("max_r", 8, 1, 255)
			b := &variableBlur{least: float32(2*least + 1), most: float32(2*max(most, least+1) + 1)}
			return &planeCombiner{
				FormatFilter: pixels.NewFormatFilter(c, withoutFormats(blurFormats, "yuv440p10")+" gbrpf32 gbrapf32"),
				planes:       o.Int("planes", 15, 0, 15), options: avfilter.ParseSyncOptions(o),
				sync: []avfilter.SyncInput{
					{Level: 2, Before: avfilter.ExtensionStop, After: avfilter.ExtensionInfinity},
					{Level: 1, Before: avfilter.ExtensionNone, After: avfilter.ExtensionInfinity},
				},
				whole: b.blur,
			}, nil
		},
	})
}

// variableBlur replaces each value with the mean value of a square. The size of the square comes from a second picture.
type variableBlur struct {
	least, most float32 // The widths of the smallest and the largest square.
	narrow      []uint32
	wide        []uint64
	real        []float64
}

// blur changes a plane.
//
// Parameters:
//   - dst: receives the plane.
//   - inputs: the plane, and the plane with the sizes.
//   - depth: the number of bits in a value.
func (b *variableBlur) blur(dst pixels.RowSet, inputs []pixels.RowSet, depth int) {
	switch {
	case depth <= 8:
		b.narrow = blurVariable[uint8](b, dst, inputs, b.narrow, 255)
	case depth <= 16:
		b.wide = blurVariable[uint16](b, dst, inputs, b.wide, float32(int(1)<<depth-1))
	default:
		b.real = blurVariable[float32](b, dst, inputs, b.real, 0)
	}
}

// radius returns the integer part and the fraction of a radius.
//
// Parameters:
//   - size: the relative size, from one to two times the largest value plus one.
//   - scale: the factor for the size.
func (b *variableBlur) radius(size, scale float32) (whole int32, fraction float32) {
	r := b.least + float32(max(0, size-b.least)*scale)
	whole = int32(r)
	return whole, r - float32(whole)
}

// blurVariable changes a plane. A table with the sum of the values above and at the left side of each position gives the sum of
// each square.
//
// Parameters:
//   - b: the options.
//   - dst, inputs: refer to blur.
//   - table: the memory for the table, or nil.
//   - limit: the largest value, or zero for floating-point values.
//
// The result is the memory for the table.
func blurVariable[T pixels.Value, S uint32 | uint64 | float64](b *variableBlur, dst pixels.RowSet, inputs []pixels.RowSet, table []S, limit float32) []S {
	width, height := len(avutil.View[T](dst.Row(0))), dst.Height
	if width < 2 || height < 2 {
		dst.CopyFrom(inputs[0])
		return table
	}
	if len(table) < width*height {
		table = make([]S, width*height)
	}
	// The table does not need the sums that contain the last row or the last column. A table from a different plane has old values.
	clear(table[:width])
	for y := 1; y < height; y++ {
		table[y*width] = 0
		above, row := table[(y-1)*width:][:width], table[y*width:][:width]
		var sum S
		for x, v := range avutil.View[T](inputs[0].Row(y - 1))[:width-1] {
			sum += S(v)
			row[x+1] = sum + above[x+1]
		}
	}
	scale := b.most - b.least
	if limit > 0 {
		scale /= limit
	}
	for y := range height {
		row := avutil.View[T](dst.Row(y))
		// mean returns the mean value of a square. A square does not contain its last row and its last column.
		mean := func(x, radius int) S {
			left, right := x-min(radius, x), x+min(radius, width-x-1)
			top, bottom := y-min(radius, y), y+min(radius, height-y-1)
			sum := table[bottom*width+right] + table[top*width+left] - table[bottom*width+left] - table[top*width+right]
			return sum / S((right-left)*(bottom-top))
		}
		for x, v := range avutil.View[T](inputs[1].Row(y)) {
			radius, fraction := b.radius(2*float32(v)+1, scale)
			first, second := float32(mean(x, int(radius))), float32(mean(x, int(radius)+1))
			result := first + float32((second-first)*fraction)
			if limit > 0 {
				result = min(max(float32(math.RoundToEven(float64(result))), 0), limit)
			}
			row[x] = T(result)
		}
	}
	return table
}
