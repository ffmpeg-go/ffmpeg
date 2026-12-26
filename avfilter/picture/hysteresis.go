// filter that keeps the connected areas of a picture
// Copyright (c) 2013 Oka Motofumi (chikuzen.mo at gmail dot com)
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

// Ported to Go from libavfilter/vf_hysteresis.c in FFmpeg 9.1.

package picture

import (
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "hysteresis", Description: "Grow first stream into second stream by connecting components.", Timeline: avfilter.InternalTimeline,
		Options: append([]string{"planes", "threshold"}, avfilter.SyncOptionNames...),
		Inputs:  []avfilter.Pad{{Name: "base", Type: avutil.MediaVideo}, {Name: "alt", Type: avutil.MediaVideo}}, Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			threshold := o.Int("threshold", 0, 0, math.MaxUint16)
			return &planeCombiner{
				FormatFilter: pixels.NewFormatFilter(c, blurFormats), planes: o.Int("planes", 15, 0, 15), after: avfilter.ExtensionInfinity,
				options: avfilter.ParseSyncOptions(o),
				whole: func(dst pixels.RowSet, inputs []pixels.RowSet, depth int) {
					if depth > 8 {
						growAreas[uint16](dst, inputs[0], inputs[1], threshold)
					} else {
						growAreas[uint8](dst, inputs[0], inputs[1], threshold)
					}
				},
			}, nil
		},
	})
}

// growAreas copies the areas of a plane that contain a minimum of one position from another plane. An area consists of values larger than
// the threshold that are next to each other, also diagonally. The other values become zero.
//
// Parameters:
//   - dst: receives the areas.
//   - base: the plane that selects the areas. Its value must also be larger than the threshold.
//   - alt: the plane that has the areas.
//   - threshold: the threshold.
func growAreas[T uint8 | uint16](dst, base, alt pixels.RowSet, threshold int) {
	view := func(plane pixels.RowSet) [][]T {
		rows := make([][]T, plane.Height)
		for y := range rows {
			rows[y] = avutil.View[T](plane.Row(y))
		}
		return rows
	}
	out, bases, alts := view(dst), view(base), view(alt)
	for _, row := range out {
		clear(row)
	}
	type position struct{ x, y int32 }
	var stack []position // The positions whose neighbors are not examined yet.
	// add copies a value. A copied value is never zero, thus the function copies each value only once.
	add := func(x, y int) {
		if v := alts[y][x]; int(v) > threshold && out[y][x] == 0 {
			out[y][x] = v
			stack = append(stack, position{int32(x), int32(y)})
		}
	}
	for y, row := range bases {
		for x, v := range row {
			if int(v) <= threshold {
				continue
			}
			add(x, y)
			for len(stack) > 0 {
				p := stack[len(stack)-1]
				stack = stack[:len(stack)-1]
				for nearY := max(int(p.y)-1, 0); nearY <= min(int(p.y)+1, dst.Height-1); nearY++ {
					for nearX := max(int(p.x)-1, 0); nearX <= min(int(p.x)+1, len(row)-1); nearX++ {
						add(nearX, nearY)
					}
				}
			}
		}
	}
}
