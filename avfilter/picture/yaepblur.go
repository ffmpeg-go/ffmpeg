// blur that keeps edges
// Copyright (c) 2019 Leo Zhang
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

// Ported to Go from libavfilter/vf_yaepblur.c in FFmpeg 9.1.

package picture

import (
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "yaepblur", Description: "Yet another edge preserving blur filter.", Timeline: avfilter.GenericTimeline,
		Commands: avfilter.AllOptions,
		Options:  []string{"radius", "planes", "sigma"}, Aliases: map[string]string{"r": "radius", "p": "planes", "s": "sigma"},
		Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			return &varianceBlur{
				planeFilter: planeFilter{pixels.NewFormatFilter(c, withoutFormats(blurFormats, "yuv440p10")), o.Int("planes", 1, 0, 15)},
				radius:      o.Int("radius", 3, 0, math.MaxInt32), sigma: uint64(o.Int("sigma", 128, 1, math.MaxInt32)),
			}, nil
		},
	})
}

// varianceBlur mixes each value with the mean value of the values near it. If the variance of these values is large, the position
// is near an edge, and the value itself has a large weight.
type varianceBlur struct {
	planeFilter
	radius int
	sigma  uint64     // The weight of the mean value.
	sums   []valueSum // The sums of a part of each column.
}

// valueSum contains the sum of values and the sum of their squares.
type valueSum struct{ linear, square uint64 }

// ConfigureInput implements [avfilter.InputConfigurer].
func (b *varianceBlur) ConfigureInput(in *avfilter.Link) error {
	b.radius = min(b.radius, (min(in.Width, in.Height)+1)/2)
	return nil
}

// FilterFrame implements [avfilter.FrameFilter].
func (b *varianceBlur) FilterFrame(in *avfilter.Link, frame *avutil.Frame) error {
	if b.radius == 0 {
		return in.Dst.Outputs[0].Push(frame)
	}
	return pixels.Draw(b.Context, frame, func(out *avutil.Frame) {
		sources, wide := pixels.PlaneRows(frame), frame.PixelFormat.Descriptor().Component[0].Depth > 8
		for i, dst := range pixels.PlaneRows(out) {
			switch {
			case b.selected>>i&1 == 0:
				dst.CopyFrom(sources[i])
			case wide:
				blurWithVariance[uint16](b, dst, sources[i])
			default:
				blurWithVariance[uint8](b, dst, sources[i])
			}
		}
	})
}

// blurWithVariance changes a plane. It keeps the sums of the columns, thus the time does not depend on the radius.
//
// Parameters:
//   - b: the filter.
//   - dst: receives the plane.
//   - src: the plane.
func blurWithVariance[T uint8 | uint16](b *varianceBlur, dst, src pixels.RowSet) {
	row := func(y int) []T { return avutil.View[T](src.Row(y)) }
	width, height := len(row(0)), src.Height
	b.sums = append(b.sums[:0], make([]valueSum, width)...)
	for y := range min(b.radius, height) {
		addToSums(b.sums, row(y))
	}
	for y := range height {
		if y+b.radius < height {
			addToSums(b.sums, row(y+b.radius))
		}
		if y > b.radius {
			removeFromSums(b.sums, row(y-b.radius-1))
		}
		rows := min(y+b.radius+1, height) - max(y-b.radius, 0)
		blurVarianceRow(b, avutil.View[T](dst.Row(y)), row(y), rows)
	}
}

// addToSums adds a row to the sums of the columns.
//
// Parameters:
//   - sums: the sums.
//   - row: the row.
func addToSums[T uint8 | uint16](sums []valueSum, row []T) {
	for x, v := range row[:len(sums)] {
		sums[x].linear += uint64(v)
		sums[x].square += uint64(v) * uint64(v)
	}
}

// removeFromSums subtracts a row from the sums of the columns.
//
// Parameters: refer to [addToSums].
func removeFromSums[T uint8 | uint16](sums []valueSum, row []T) {
	for x, v := range row[:len(sums)] {
		sums[x].linear -= uint64(v)
		sums[x].square -= uint64(v) * uint64(v)
	}
}

// blurVarianceRow calculates a row from the sums of the columns.
//
// Parameters:
//   - b: the filter.
//   - dst: receives the row.
//   - src: the row.
//   - rows: the number of rows in the sums.
func blurVarianceRow[T uint8 | uint16](b *varianceBlur, dst, src []T, rows int) {
	var total valueSum
	add := func(s valueSum) { total.linear += s.linear; total.square += s.square }
	for _, s := range b.sums[:min(b.radius, len(dst))] {
		add(s)
	}
	for x, v := range src[:len(dst)] {
		if x+b.radius < len(dst) {
			add(b.sums[x+b.radius])
		}
		if x > b.radius {
			total.linear -= b.sums[x-b.radius-1].linear
			total.square -= b.sums[x-b.radius-1].square
		}
		count := uint64(rows * (min(x+b.radius+1, len(dst)) - max(x-b.radius, 0)))
		mean := total.linear / count
		variance := (total.square - total.linear*total.linear/count) / count
		dst[x] = T((b.sigma*mean + variance*uint64(v)) / (b.sigma + variance))
	}
}
