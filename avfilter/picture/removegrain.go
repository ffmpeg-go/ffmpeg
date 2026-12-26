// Removal of grain from the 8 neighbors of each value
// Copyright (c) 2012 Laurent de Soras
// Copyright (c) 2013 Fredrik Mellbin
// Copyright (c) 2015 Paul B Mahol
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

// Ported to Go from libavfilter/vf_removegrain.c in FFmpeg 9.1.

package picture

import (
	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/kernel"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "removegrain", Description: "Remove grain.", Options: []string{"m0", "m1", "m2", "m3"},
		Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads, Timeline: avfilter.GenericTimeline,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			r := &removeGrain{}
			for i := range r.modes {
				r.modes[i] = o.Int([]string{"m0", "m1", "m2", "m3"}[i], 0, 0, 24)
				if r.modes[i] != 0 {
					r.selected |= 1 << i
				}
			}
			r.FormatFilter = pixels.NewFormatFilter(c, "gray yuvj411p gbrp gbrap "+pixels.YUVFormats8)
			return r, nil
		},
	})
}

// removeGrain replaces each value with a function of its 8 neighbors.
type removeGrain struct {
	planeFilter
	modes [4]int // The function for each plane.
}

// FilterFrame implements [avfilter.FrameFilter].
func (r *removeGrain) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	return pixels.Replace(r.Context, frame, func(out *avutil.Frame) {
		// The modes 13 to 16 change only the even or only the odd rows. As in FFmpeg, this applies to all planes.
		var keep [2]bool
		for i := range frame.PixelFormat.Descriptor().Planes() {
			if mode := r.modes[i]; mode >= 13 && mode <= 16 {
				keep[mode&1] = true
			}
		}
		r.each(frame, func(plane int) {
			_, height := pixels.PlaneSize(frame, plane)
			y := -1
			neighborhood{across: 1, down: 1}.each(out, frame, plane, func(dst []uint16, rows [][]uint16) {
				y++
				last := len(dst) - 1
				copy(dst, rows[1][1:])
				if y > 0 && y < height-1 && last > 1 && !keep[y&1] {
					grainRow.Best(dst[1:last], (*[3][]uint16)(rows), r.modes[plane])
				}
			})
		})
	})
}

// grainRow has the versions of the function that calculates a row.
var grainRow = kernel.New(grainPlain)

// The neighbors of a value have these indexes. The pair i contains the opposite neighbors i and 7-i.
//
//	0 1 2
//	3   4
//	5 6 7

// grainPlain calculates a row.
//
// Parameters:
//   - dst: receives the values.
//   - rows: the row above, the current row and the row below. The value rows[1][x+2] is the center for dst[x].
//   - mode: the number of the function.
func grainPlain(dst []uint16, rows *[3][]uint16, mode int) {
	calculate := grainFunction(mode)
	above, center, below := rows[0][1:], rows[1][1:], rows[2][1:]
	for x := range dst {
		a, b, c := above[x:][:3], center[x:][:3], below[x:][:3]
		dst[x] = uint16(calculate(int(b[1]), &[8]int{int(a[0]), int(a[1]), int(a[2]), int(b[0]), int(b[2]), int(c[0]), int(c[1]), int(c[2])}))
	}
}

// grainFunction returns the function for a mode.
//
// Parameters:
//   - mode: the number of the function.
func grainFunction(mode int) func(center int, around *[8]int) int {
	switch {
	case mode <= 4:
		// The value moves into the range of its neighbors, but without the mode-1 lowest and highest ones.
		return func(c int, a *[8]int) int {
			sorted := *a
			for _, pair := range sortingNetwork {
				low, high := &sorted[pair[0]], &sorted[pair[1]]
				*low, *high = min(*low, *high), max(*low, *high)
			}
			return min(max(c, sorted[mode-1]), sorted[8-mode])
		}
	case mode <= 9 || mode == 18:
		return func(c int, a *[8]int) int {
			low, high := pairCosts[mode].choose(c, a)
			return min(max(c, low), high)
		}
	case mode == 10:
		return nearestNeighbor
	case mode <= 12:
		return func(c int, a *[8]int) int {
			return (4*c + 2*(a[1]+a[3]+a[4]+a[6]) + a[0] + a[2] + a[5] + a[7] + 8) >> 4
		}
	case mode <= 14:
		return func(c int, a *[8]int) int {
			low, high := pairCosts[mode].choose(c, a)
			return (low + high + 1) >> 1
		}
	case mode <= 16:
		return func(c int, a *[8]int) int {
			low, high := pairCosts[mode].choose(c, a)
			return min(max((2*(a[1]+a[6])+a[0]+a[2]+a[5]+a[7]+4)>>3, low), high)
		}
	case mode == 17:
		// The value moves into the range that all pairs have. If there is no such range, the function uses the gap.
		return func(c int, a *[8]int) int {
			low, high := 0, 255
			for i := range 4 {
				low, high = max(low, min(a[i], a[7-i])), min(high, max(a[i], a[7-i]))
			}
			return min(max(c, min(low, high)), max(low, high))
		}
	case mode <= 20:
		return func(c int, a *[8]int) int {
			sum := 4
			for _, v := range a {
				sum += v
			}
			if mode == 19 {
				return sum >> 3
			}
			return (sum + c) / 9
		}
	case mode <= 22:
		// The value moves into the range of the mean values of the pairs. Mode 21 rounds them down for the lower limit.
		round := mode - 21
		return func(c int, a *[8]int) int {
			low, high := 255, 0
			for i := range 4 {
				sum := a[i] + a[7-i]
				low, high = min(low, (sum+round)>>1), max(high, (sum+1)>>1)
			}
			return min(max(c, low), high)
		}
	}
	// The distance from a pair decreases, but the change is not larger than the distance between the neighbors in the pair.
	return func(c int, a *[8]int) int {
		down, up := 0, 0
		for i := range 4 {
			low, high := min(a[i], a[7-i]), max(a[i], a[7-i])
			above, below, spread := c-high, low-c, high-low
			if mode == 23 {
				down, up = max(down, min(above, spread)), max(up, min(below, spread))
			} else {
				down, up = max(down, min(above, spread-above)), max(up, min(below, spread-below))
			}
		}
		return c - down + up
	}
}

// sortingNetwork has the comparisons that sort 8 values.
var sortingNetwork = [19][2]uint8{
	{0, 1}, {2, 3}, {4, 5}, {6, 7}, {0, 2}, {1, 3}, {4, 6}, {5, 7}, {1, 2}, {5, 6}, {0, 4}, {1, 5}, {2, 6}, {3, 7}, {2, 4}, {3, 5}, {1, 2}, {3, 4}, {5, 6},
}

// pairCost tells how to select one pair of neighbors. The function selects the pair with the lowest cost.
type pairCost struct {
	distance int  // The factor for the distance from the center to the range of the pair.
	spread   int  // The factor for the distance between the two neighbors.
	farthest bool // The cost is the distance to the neighbor that is farther away.
	diagonal bool // Ignore the pair in the same row.
}

// pairCosts has the costs for the modes that select a pair.
var pairCosts = [...]pairCost{
	5: {distance: 1}, 6: {distance: 2, spread: 1}, 7: {distance: 1, spread: 1}, 8: {distance: 1, spread: 2}, 9: {spread: 1},
	13: {spread: 1, diagonal: true}, 14: {spread: 1, diagonal: true}, 15: {spread: 1, diagonal: true}, 16: {spread: 1, diagonal: true},
	18: {farthest: true},
}

// pairOrder has the pairs in the order of the comparison. If the costs are equal, the last pair has priority.
var pairOrder = [4]int{0, 2, 1, 3}

// choose returns the lower and the higher value of the best pair.
//
// Parameters:
//   - c: the center.
//   - a: the neighbors.
func (p *pairCost) choose(c int, a *[8]int) (bestLow, bestHigh int) {
	order := pairOrder[:]
	if p.diagonal {
		order = order[:3]
	}
	best := 1 << 16
	for _, i := range order {
		low, high := min(a[i], a[7-i]), max(a[i], a[7-i])
		cost := p.distance*max(low-c, c-high, 0) + p.spread*(high-low)
		if p.farthest {
			cost = max(c-low, high-c)
		}
		if cost <= best {
			best, bestLow, bestHigh = cost, low, high
		}
	}
	return bestLow, bestHigh
}

// neighborOrder has the neighbors in the order of the comparison. If the distances are equal, the last one has priority.
var neighborOrder = [8]int{3, 4, 0, 2, 1, 5, 7, 6}

// nearestNeighbor returns the neighbor with the smallest difference to the center.
//
// Parameters:
//   - c: the center.
//   - a: the neighbors.
func nearestNeighbor(c int, a *[8]int) (nearest int) {
	best := 256
	for _, i := range neighborOrder {
		if d := distance(c, a[i]); d <= best {
			best, nearest = d, a[i]
		}
	}
	return nearest
}
