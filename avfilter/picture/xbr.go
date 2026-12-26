// The filter xbr.
// Copyright (c) 2011, 2012 Hyllian/Jararaca <sergiogdb@gmail.com>
// Copyright (c) 2014 Arwa Arif <arwaarif1994@gmail.com>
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

// Ported to Go from libavfilter/vf_xbr.c in FFmpeg 9.1.

package picture

import (
	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "xbr", Description: "Scale the input using xBR algorithm.", Options: []string{"n"},
		Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			factor := o.Int("n", 3, 2, 4)
			return &enlarger{FormatFilter: pixels.NewFormatFilter(c, "bgr0"), blockMaker: newXBR(factor), factor: factor, usesYUV: true}, nil
		},
	})
}

// xbr finds edges near each corner of a pixel. It mixes the corner with the color on the other side of the edge.
type xbr struct {
	corners [4]xbrCorner
	factor  int
}

// xbrCorner has the positions for one corner.
type xbrCorner struct {
	near [13]xbrPosition // The positions of the pixels. The indexes are the constants below.
	// order has the positions of the pixels of the square. If you turn the picture until the corner is at the bottom right,
	// this is the order from the top left to the bottom right.
	order [16]uint8
}

// xbrPosition is a position relative to the pixel. The first value is an index in [nearRows].
type xbrPosition struct{ row, x int }

// These are the names of the pixels near the bottom right corner:
//
//	a b c
//	d e f f4
//	g h i i4
//	  h5 i5
const (
	xbrA = iota
	xbrB
	xbrC
	xbrD
	xbrE
	xbrF
	xbrG
	xbrH
	xbrI
	xbrF4
	xbrI4
	xbrH5
	xbrI5
)

// newXBR calculates the positions for the four corners.
//
// Parameters:
//   - factor: the width of the square.
func newXBR(factor int) *xbr {
	x := &xbr{factor: factor}
	positions := [13][2]int{{-1, -1}, {0, -1}, {1, -1}, {-1, 0}, {0, 0}, {1, 0}, {-1, 1}, {0, 1}, {1, 1}, {2, 0}, {2, 1}, {0, 2}, {1, 2}}
	var square [16][2]int
	for i := range factor * factor {
		square[i] = [2]int{i % factor, i / factor}
	}
	for i := range x.corners {
		c := &x.corners[i]
		for j, p := range positions {
			c.near[j] = xbrPosition{nearReach + p[1], p[0]}
			positions[j] = [2]int{p[1], -p[0]}
		}
		for j, p := range square[:factor*factor] {
			c.order[j] = uint8(p[1]*factor + p[0])
			square[j] = [2]int{p[1], factor - 1 - p[0]}
		}
	}
	return x
}

// makeBlocks implements blockMaker.
func (f *xbr) makeBlocks(dst [][]uint32, rows *nearRows) {
	above, center, below := rows.colors[nearReach-1], rows.colors[nearReach], rows.colors[nearReach+1]
	for i := range len(center) - 2*nearReach {
		x := i + nearReach
		color := center[x]
		if color == center[x-1] && color == center[x+1] || color == above[x] && color == below[x] {
			// A corner changes only if the pixel is different from the two pixels that touch the corner.
			fillBlock(dst, i, color)
			continue
		}
		var square [16]uint32
		for j := range square {
			square[j] = color
		}
		for j := range f.corners {
			f.mixCorner(&square, &f.corners[j], rows, x)
		}
		for j, row := range dst {
			copy(row[i*f.factor:][:f.factor], square[j*f.factor:])
		}
	}
}

// yuvDistance returns the sum of the differences between the components of two colors.
//
// Parameters:
//   - a, b: the results of [toYUV].
func yuvDistance(a, b uint32) int32 {
	return distance(int32(a>>16), int32(b>>16)) + distance(int32(a>>8&0xFF), int32(b>>8&0xFF)) + distance(int32(a&0xFF), int32(b&0xFF))
}

// similar tells if the difference between two colors is small.
//
// Parameters:
//   - a, b: the results of [toYUV].
func similar(a, b uint32) bool { return yuvDistance(a, b) < 155 }

// mixCorner changes one corner of a square.
//
// Parameters:
//   - square: the pixels of the square.
//   - corner: the positions for the corner.
//   - rows: the rows of the input.
//   - x: the position in the rows.
func (f *xbr) mixCorner(square *[16]uint32, corner *xbrCorner, rows *nearRows, x int) {
	near := &corner.near
	color := func(name int) uint32 { return rows.colors[near[name].row][x+near[name].x] }
	e, h, right := color(xbrE), color(xbrH), color(xbrF)
	if e == h || e == right {
		return
	}
	var yuv [13]uint32
	for i, p := range near {
		yuv[i] = rows.yuv[p.row][x+p.x]
	}
	pairs := func(a, b int) int32 { return yuvDistance(yuv[a], yuv[b]) }
	across := pairs(xbrE, xbrC) + pairs(xbrE, xbrG) + pairs(xbrI, xbrH5) + pairs(xbrI, xbrF4) + pairs(xbrH, xbrF)<<2
	along := pairs(xbrH, xbrD) + pairs(xbrH, xbrI5) + pairs(xbrF, xbrI4) + pairs(xbrF, xbrB) + pairs(xbrE, xbrI)<<2
	if across > along {
		return
	}
	other := h
	if pairs(xbrE, xbrF) <= pairs(xbrE, xbrH) {
		other = right
	}
	last := &square[corner.order[f.factor*f.factor-1]]
	if across == along || !f.isEdge(&yuv) {
		*last = halve(*last, other)
		return
	}
	low, high := pairs(xbrF, xbrG), pairs(xbrH, xbrC)
	left := low<<1 <= high && e != color(xbrG) && color(xbrD) != color(xbrG)
	up := low >= high<<1 && e != color(xbrC) && color(xbrB) != color(xbrC)
	xbrMixers[f.factor-2](square, &corner.order, other, left, up)
}

// isEdge tells if the colors near the corner have the pattern of an edge.
//
// Parameters:
//   - yuv: the results of [toYUV] for the pixels near the corner.
func (f *xbr) isEdge(yuv *[13]uint32) bool {
	is := func(a, b int) bool { return similar(yuv[a], yuv[b]) }
	if is(xbrE, xbrG) || is(xbrE, xbrC) {
		return true
	}
	if f.factor == 3 {
		return !is(xbrF, xbrB) && !is(xbrF, xbrC) || !is(xbrH, xbrD) && !is(xbrH, xbrG) ||
			is(xbrE, xbrI) && (!is(xbrF, xbrF4) && !is(xbrF, xbrI4) || !is(xbrH, xbrH5) && !is(xbrH, xbrI5))
	}
	return !is(xbrF, xbrB) && !is(xbrH, xbrD) || is(xbrE, xbrI) && !is(xbrF, xbrI4) && !is(xbrH, xbrI5)
}

// halve returns the mean value of two colors.
//
// Parameters:
//   - a, b: the colors.
func halve(a, b uint32) uint32 { return a&0xFEFEFE>>1 + b&0xFEFEFE>>1 }

// mixColors moves a color in the direction of a second color.
//
// Parameters:
//   - a: the color.
//   - b: the second color.
//   - eighths: the part of the second color, from 0 to 8.
func mixColors(a, b, eighths uint32) uint32 {
	const redBlue, green = 0xFF00FF, 0x00FF00
	return redBlue&(a&redBlue+(b&redBlue-a&redBlue)*eighths>>3) | green&(a&green+(b&green-a&green)*eighths>>3)
}

// xbrMixer changes the pixels of a square on one side of an edge.
//
// Parameters:
//   - square: the pixels.
//   - order: refer to [xbrCorner].
//   - color: the color on the other side of the edge.
//   - left, up: the edge is almost horizontal or almost vertical.
type xbrMixer func(square *[16]uint32, order *[16]uint8, color uint32, left, up bool)

// xbrMixers are the functions for the factors 2, 3 and 4.
var xbrMixers = [3]xbrMixer{
	func(square *[16]uint32, order *[16]uint8, color uint32, left, up bool) {
		p := func(i int) *uint32 { return &square[order[i]] }
		switch {
		case left && up:
			*p(3) = mixColors(*p(3), color, 7)
			*p(2) = mixColors(*p(2), color, 2)
			*p(1) = *p(2)
		case left:
			*p(3) = mixColors(*p(3), color, 6)
			*p(2) = mixColors(*p(2), color, 2)
		case up:
			*p(3) = mixColors(*p(3), color, 6)
			*p(1) = mixColors(*p(1), color, 2)
		default:
			*p(3) = halve(*p(3), color)
		}
	},
	func(square *[16]uint32, order *[16]uint8, color uint32, left, up bool) {
		p := func(i int) *uint32 { return &square[order[i]] }
		switch {
		case left && up:
			*p(7) = mixColors(*p(7), color, 6)
			*p(6) = mixColors(*p(6), color, 2)
			*p(5), *p(2), *p(8) = *p(7), *p(6), color
		case left:
			*p(7) = mixColors(*p(7), color, 6)
			*p(5) = mixColors(*p(5), color, 2)
			*p(6) = mixColors(*p(6), color, 2)
			*p(8) = color
		case up:
			*p(5) = mixColors(*p(5), color, 6)
			*p(7) = mixColors(*p(7), color, 2)
			*p(2) = mixColors(*p(2), color, 2)
			*p(8) = color
		default:
			*p(8) = mixColors(*p(8), color, 7)
			*p(5) = mixColors(*p(5), color, 1)
			*p(7) = mixColors(*p(7), color, 1)
		}
	},
	func(square *[16]uint32, order *[16]uint8, color uint32, left, up bool) {
		p := func(i int) *uint32 { return &square[order[i]] }
		*p(15) = color
		switch {
		case left && up:
			*p(13) = mixColors(*p(13), color, 6)
			*p(12) = mixColors(*p(12), color, 2)
			*p(14), *p(11) = color, color
			*p(10), *p(3), *p(7) = *p(12), *p(12), *p(13)
		case left:
			*p(11) = mixColors(*p(11), color, 6)
			*p(13) = mixColors(*p(13), color, 6)
			*p(10) = mixColors(*p(10), color, 2)
			*p(12) = mixColors(*p(12), color, 2)
			*p(14) = color
		case up:
			*p(14) = mixColors(*p(14), color, 6)
			*p(7) = mixColors(*p(7), color, 6)
			*p(10) = mixColors(*p(10), color, 2)
			*p(3) = mixColors(*p(3), color, 2)
			*p(11) = color
		default:
			*p(11) = halve(*p(11), color)
			*p(14) = halve(*p(14), color)
		}
	},
}
