// VP9 video decoder: the loop filter in assembly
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

//go:build ffasm && goexperiment.simd

package vp9

import "math"

// edgeLimits has the thresholds and the widths of an edge for the assembly code. Each value has one half for each segment of the
// edge, and each byte of a half is the same. The assembly code uses the positions of the values.
type edgeLimits struct {
	edge, inside, high      [2]uint64
	width4, width8, width16 [2]uint64 // All bits are 1 if the filter can use this number of samples.
}

// edgeBetweenRows filters 16 lines that cross an edge between two rows.
//
// Parameters:
//   - pix: the first sample after the edge.
//   - stride: the distance between two rows.
//   - limits: the thresholds.
//
//go:noescape
func edgeBetweenRows(pix *uint8, stride int, limits *edgeLimits)

// edgeBetweenColumns is [edgeBetweenRows] for an edge between two columns.
//
// Parameters:
//   - pix, stride, limits: refer to edgeBetweenRows.
//   - wide: true if a segment has the width 16.
//
//go:noescape
func edgeBetweenColumns(pix *uint8, stride int, limits *edgeLimits, wide bool)

// filterEdgeAsm is [filterEdge] in assembly.
//
// Parameters: refer to edgeKernel.
func filterEdgeAsm(pix []uint8, at, across, along int, widths [2]uint8, limits [2]thresholds, shift uint) {
	reach := 4
	if max(widths[0], widths[1]) == 16 {
		reach = 8
	}
	if at < reach*across || at+(reach-1)*across+15*along+16 > len(pix) {
		filterEdge(pix, at, across, along, widths, limits, shift)
		return
	}
	const everyByte = math.MaxUint64 / 255
	a, b := &limits[0], &limits[1]
	first, second := uint64(widths[0]), uint64(widths[1])
	// The difference is negative if the width is not too small. The shift copies its sign to all bits.
	mask := func(width, least uint64) uint64 { return uint64(int64(least-1-width) >> 63) }
	l := edgeLimits{
		edge:    [2]uint64{uint64(a.edge) * everyByte, uint64(b.edge) * everyByte},
		inside:  [2]uint64{uint64(a.inside) * everyByte, uint64(b.inside) * everyByte},
		high:    [2]uint64{uint64(a.high) * everyByte, uint64(b.high) * everyByte},
		width4:  [2]uint64{mask(first, 4), mask(second, 4)},
		width8:  [2]uint64{mask(first, 8), mask(second, 8)},
		width16: [2]uint64{mask(first, 16), mask(second, 16)},
	}
	if across == 1 {
		edgeBetweenColumns(&pix[at], along, &l, reach == 8)
	} else {
		edgeBetweenRows(&pix[at], across, &l)
	}
}
