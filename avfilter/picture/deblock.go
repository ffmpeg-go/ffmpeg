// removal of the edges of blocks
// Copyright (c) 2018 Paul B Mahol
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

// Ported to Go from libavfilter/vf_deblock.c in FFmpeg 9.1.

package picture

import (
	"unsafe"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "deblock", Description: "Deblock video.", Timeline: avfilter.GenericTimeline,
		Commands: avfilter.AllOptions,
		Options:  []string{"filter", "block", "alpha", "beta", "gamma", "delta", "planes"},
		Inputs:   avfilter.VideoPads, Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			d := &deblocker{planeFilter: newPlaneFilter(c, o), block: o.Int("block", 8, 4, 512)}
			d.Formats = withoutFormats(d.Formats, "yuv440p10")
			d.strong = o.NamedInt("filter", 1, 0, 1, map[string]int{"weak": 0, "strong": 1}) == 1
			for i, name := range []string{"alpha", "beta", "gamma", "delta"} {
				value := 0.05
				if i == 0 {
					value = 0.098
				}
				d.thresholds[i] = float32(o.Float(name, value, 0, 1))
			}
			return d, nil
		},
	})
}

// deblocker makes the steps between the blocks of a picture smaller. If a step is large, or if the values near it are different, it
// is a part of the picture, and the filter does not change it.
type deblocker struct {
	planeFilter
	strong     bool // Changes three values at each side of an edge. If false, the filter changes two.
	block      int  // The width and the height of a block.
	thresholds [4]float32
}

// FilterFrame implements [avfilter.FrameFilter].
func (d *deblocker) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	return pixels.Edit(d.Context, frame, func(frame *avutil.Frame) {
		planes, depth := pixels.PlaneRows(frame), frame.PixelFormat.Descriptor().Component[0].Depth
		d.each(frame, func(plane int) {
			if depth > 8 {
				deblockPlane(d, newEdgeFilter[uint16](d, depth), planes[plane])
			} else {
				deblockPlane(d, newEdgeFilter[uint8](d, depth), planes[plane])
			}
		})
	})
}

// deblockPlane changes the edges of all blocks in a plane.
//
// Parameters:
//   - d: the options.
//   - f: the filter for one edge.
//   - plane: the plane.
func deblockPlane[T uint8 | uint16](d *deblocker, f edgeFilter[T], plane pixels.RowSet) {
	size := int(unsafe.Sizeof(T(0)))
	width, stride := plane.Width/size, plane.Stride/size
	values := avutil.View[T](plane.Data)
	for top := 0; top < plane.Height; top += d.block {
		if top > 0 && top < plane.Height-d.block {
			f.apply(values, top*stride, stride, 1, width, false)
		}
		// An edge near the right side has too few values after it.
		for x := d.block; x+f.reach <= width; x += d.block {
			// As in FFmpeg, the first row that does not change is the end of the changes at the edge of the block.
			f.apply(values, top*stride+x, 1, stride, min(d.block, plane.Height-top), true)
		}
	}
}

// edgeFilter changes the values at the two sides of an edge.
type edgeFilter[T uint8 | uint16] struct {
	strong                    bool
	reach                     int   // The number of values that the filter reads after the edge.
	step, before, after, next int32 // If one of these differences is not smaller than its threshold, the values do not change.
	limit                     int32 // The largest value.
}

// newEdgeFilter calculates the thresholds.
//
// Parameters:
//   - d: the options.
//   - depth: the number of bits in a value.
func newEdgeFilter[T uint8 | uint16](d *deblocker, depth int) edgeFilter[T] {
	limit := int32(1)<<depth - 1
	threshold := func(i int) int32 { return int32(d.thresholds[i] * float32(limit)) }
	f := edgeFilter[T]{strong: d.strong, reach: 2, step: threshold(0), before: threshold(1), after: threshold(2), next: threshold(3), limit: limit}
	if d.strong {
		f.reach = 3
	}
	return f
}

// apply changes the values at an edge, or at several parallel edges.
//
// Parameters:
//   - values: the values of the plane.
//   - position: the position of the first value after the edge.
//   - across: the distance between two values that are next to each other across the edge.
//   - along: the distance between two lines that the filter changes.
//   - count: the number of lines.
//   - stop: tells the function to stop at the first line that it does not change.
func (f *edgeFilter[T]) apply(values []T, position, across, along, count int, stop bool) {
	clip := func(v int32) T { return T(min(max(v, 0), f.limit)) }
	different := func(a, b T, threshold int32) bool {
		d := int32(a) - int32(b)
		return max(d, -d) >= threshold
	}
	unchanged := false
	for ; count > 0 && !(stop && unchanged); count, position = count-1, position+along {
		unchanged = true
		p1, p0, q0, q1 := &values[position-2*across], &values[position-across], &values[position], &values[position+across]
		if different(*q0, *p0, f.step) || different(*p0, *p1, f.before) {
			continue
		}
		step := int32(*q0) - int32(*p0)
		if !f.strong {
			if different(*q0, *q1, f.after) {
				continue
			}
			unchanged = false
			*p1, *p0 = clip(int32(*p1)+step/8), clip(int32(*p0)+step/2)
			*q0, *q1 = clip(int32(*q0)-step/2), clip(int32(*q1)-step/8)
			continue
		}
		p2, q2 := &values[position-3*across], &values[position+2*across]
		if different(*q1, *q2, f.after) || different(*q0, *q1, f.next) {
			continue
		}
		unchanged = false
		*p2, *p1, *p0 = clip(int32(*p2)+step/8), clip(int32(*p1)+step/4), clip(int32(*p0)+step/2)
		*q0, *q1, *q2 = clip(int32(*q0)-step/2), clip(int32(*q1)-step/4), clip(int32(*q2)-step/8)
	}
}
