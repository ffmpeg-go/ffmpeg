// Common parts of the filters that enlarge pixel art.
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

// Ported to Go from libavfilter/vf_xbr.c and libavfilter/vf_hqx.c in FFmpeg 9.1.

package picture

import (
	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

// enlarger replaces each pixel with a square of pixels. The colors of the square depend on the adjacent pixels.
type enlarger struct {
	pixels.FormatFilter
	blockMaker
	factor  int  // The width and the height of the square.
	usesYUV bool // The maker of the squares needs the list yuv of the rows.
}

// blockMaker calculates the squares for one row of the input.
type blockMaker interface {
	// makeBlocks writes one row of squares.
	//
	// Parameters:
	//   - dst: receives the rows of the squares. The number of rows is the factor.
	//   - rows: the row of the input and the rows near it.
	makeBlocks(dst [][]uint32, rows *nearRows)
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (e *enlarger) ConfigureOutput(out *avfilter.Link) error {
	in := e.Context.Inputs[0]
	out.Width, out.Height = in.Width*e.factor, in.Height*e.factor
	return nil
}

// FilterFrame implements [avfilter.FrameFilter].
func (e *enlarger) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	return pixels.Draw(e.Context, frame, func(out *avutil.Frame) {
		src, dst := pixels.PlaneRows(frame)[0], pixels.PlaneRows(out)[0]
		rows, blocks := newNearRows(src, e.usesYUV), make([][]uint32, e.factor)
		for y := range frame.Height {
			for i := range blocks {
				blocks[i] = avutil.View[uint32](dst.Row(y*e.factor + i))
			}
			rows.move(y)
			e.makeBlocks(blocks, rows)
		}
	})
}

// fillBlock writes a square that has only one color.
//
// Parameters:
//   - dst: the rows of the squares.
//   - index: the index of the square.
//   - color: the color.
func fillBlock(dst [][]uint32, index int, color uint32) {
	for _, row := range dst {
		square := row[index*len(dst):][:len(dst)]
		for i := range square {
			square[i] = color
		}
	}
}

// nearReach is the largest distance from a pixel to the pixels that a filter examines.
const nearReach = 2

// nearRows has a row of a picture and the two rows on each side of it. Each list starts nearReach pixels before the row and
// ends nearReach pixels after it. The nearest pixel of the picture replaces a pixel outside the picture.
type nearRows struct {
	src    pixels.RowSet
	colors [2*nearReach + 1][]uint32
	yuv    [2*nearReach + 1][]uint32 // The colors after the conversion with the function toYUV, or empty lists.
}

// newNearRows returns the rows for the first row of a picture.
//
// Parameters:
//   - src: the picture.
//   - convert: also make the lists yuv.
func newNearRows(src pixels.RowSet, convert bool) *nearRows {
	n := &nearRows{src: src}
	for i := range n.colors {
		n.colors[i] = make([]uint32, src.Width/4+2*nearReach)
		if convert {
			n.yuv[i] = make([]uint32, len(n.colors[i]))
		}
		n.load(i, i-nearReach)
	}
	return n
}

// load reads a row.
//
// Parameters:
//   - index: the index in the lists.
//   - y: the index of the row in the picture.
func (n *nearRows) load(index, y int) {
	colors, yuv := n.colors[index], n.yuv[index]
	copy(colors[nearReach:], avutil.View[uint32](n.src.Row(min(max(y, 0), n.src.Height-1))))
	last := len(colors) - nearReach - 1
	for i := range nearReach {
		colors[i], colors[last+1+i] = colors[nearReach], colors[last]
	}
	for x := range yuv {
		yuv[x] = toYUV(colors[x])
	}
}

// move goes to a row. The function must get all rows in their order.
//
// Parameters:
//   - y: the index of the row.
func (n *nearRows) move(y int) {
	if y == 0 {
		return
	}
	last := len(n.colors) - 1
	colors, yuv := n.colors[0], n.yuv[0]
	copy(n.colors[:], n.colors[1:])
	copy(n.yuv[:], n.yuv[1:])
	n.colors[last], n.yuv[last] = colors, yuv
	n.load(last, y+nearReach)
}

// toYUV converts a color to luma and color differences. The result has the luma in the bits 16 to 23.
//
// Parameters:
//   - color: the color. It has red in the bits 16 to 23, green in the bits 8 to 15 and blue in the bits 0 to 7.
func toYUV(color uint32) uint32 {
	r, g, b := int32(color>>16&0xFF), int32(color>>8&0xFF), int32(color&0xFF)
	y := (299*r + 587*g + 114*b) / 1000
	u := (-169*(r-g)+500*(b-g))/1000 + 128
	v := (500*(r-g)-81*(b-g))/1000 + 128
	return uint32(y<<16 | u<<8 | v)
}
