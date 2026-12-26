// Pixels of VP5 and VP6
// Copyright (C) 2006 Aurelien Jacobs <aurel@gnuage.org>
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

// Ported to Go from libavcodec/vp56.c and libavcodec/vp6.c in FFmpeg 9.1.

package vp6

import (
	"github.com/avsuite-go/ffmpeg/avcodec/blocks"
)

// movement has the pixels of a reference for one block with a vector that is not a full number of pixels.
type movement struct {
	dst           []byte
	src           []byte // The first pixel is two rows and two columns before the block.
	dstStride     int
	stride        int
	first, second int // The indexes of the full position nearest to zero, and the next one in the direction of the vector.
	vector        vector
	isLuma        bool
}

// paint makes the pixels of a macroblock.
//
// Parameters:
//   - x, y: the position of the macroblock.
func (l *layer) paint(x, y int) {
	l.predictFirst(x)
	reference := l.references[typeReferences[l.kind]]
	if reference == nil {
		l.coefficients = [6]blocks.Block{}
		return
	}
	target := l.references[inside]
	count := len(l.coefficients)
	if l.isAlpha {
		count = 4 // The chroma blocks have no use.
		l.coefficients[4][0], l.coefficients[5][0] = 0, 0
	}
	for i := range count {
		plane := l.planeOf(i)
		stride, step := target.Linesize[plane], 1
		column, row := 8*x, 8*y
		if i < 4 {
			column, row = 16*x+i&1*8, 16*y+i>>1*8
			if l.isField {
				row, step = 16*y+i>>1, 2
			}
		}
		at := row*stride + column
		dst := target.Data[plane][at:]
		switch l.kind {
		case typeInside:
			l.writeBlock(dst, stride*step, i)
			continue
		case typeStill, typeGoldenStill:
			blocks.CopyBlock(dst, reference.Data[plane][at:], stride*step, stride*step, 8, 8)
		default:
			size := 16 >> min(i>>2, 1)
			source := blocks.Plane{Pix: reference.Data[plane], Stride: stride, Width: size * l.columns, Height: size * l.rows}
			l.predict(dst, &source, column, row, step, i)
		}
		l.addBlock(dst, stride*step, i)
	}
}

// predict makes a block from the pixels of a reference.
//
// Parameters:
//   - dst: gets the pixels.
//   - source: the plane of the reference.
//   - x, y: the position of the block.
//   - step: the distance between two rows of the block, which is 2 for the rows of a field.
//   - i: the number of the block.
func (l *layer) predict(dst []byte, source *blocks.Plane, x, y, step, i int) {
	const (
		before     = 2  // The number of columns before the block that the filters can use.
		width      = 16 // The number of columns that they can use. It is larger than necessary, because a copy is then faster.
		filterSize = 12
	)
	v, parts := l.vectors[i], l.version.parts()
	if i >= 4 {
		parts *= 2
	}
	moveX, moveY := int(v.x)/parts, int(v.y)/parts
	above := 2 // The number of rows above the block.
	if l.isField && i >= 4 {
		above = 4 // This changes the rows of the edge filter, because it starts at the first row.
	}
	height := above + 12
	x, y = x+moveX-before, y+moveY-above*step
	src, srcStride := source.Block(x, y, width, height*step, l.spare[:], width)
	if l.filters {
		// The edges of the blocks in the reference are at these distances from the first pixel.
		moveX, moveY = moveX&7, moveY&7
		if (moveX != 0 || moveY != 0) && &src[0] != &l.spare[0] {
			blocks.CopyBlock(l.spare[:], src, width, srcStride, width, height*step)
			src, srcStride = l.spare[:], width
		}
		if moveX != 0 {
			blocks.FilterEdge(src[8-moveX:], 1, srcStride*step, filterSize, l.limit)
		}
		if moveY != 0 {
			blocks.FilterEdge(src[(8-moveY)*srcStride*step:], srcStride*step, 1, filterSize, l.limit)
		}
	}
	srcStride *= step
	first := above*srcStride + before
	second := first
	if fraction := int(v.x) & (parts - 1); fraction != 0 {
		second += sign(v.x)
	}
	if fraction := int(v.y) & (parts - 1); fraction != 0 {
		second += sign(v.y) * srcStride
	}
	dstStride := source.Stride * step
	if first == second {
		blocks.CopyBlock(dst, src[first:], dstStride, srcStride, 8, 8)
		return
	}
	l.version.move(l, &movement{dst, src, dstStride, srcStride, first, second, v, i < 4})
}

// sign returns 1 for a positive number, and -1 for others.
//
// Parameters:
//   - v: the number.
func sign(v int16) int {
	if v > 0 {
		return 1
	}
	return -1
}

// writeBlock writes the pixels of a block without a reference.
//
// Parameters:
//   - dst, stride: the pixels and the distance between two rows.
//   - i: the number of the block.
func (l *layer) writeBlock(dst []byte, stride, i int) {
	l.limitCorner(i)
	blocks.WriteOn2(dst, stride, &l.coefficients[i])
}

// addBlock adds the coefficients of a block to the pixels.
//
// Parameters: refer to writeBlock.
func (l *layer) addBlock(dst []byte, stride, i int) {
	if l.largest[i] <= 1 {
		blocks.AddMeanOn2(dst, stride, &l.coefficients[i])
		return
	}
	l.limitCorner(i)
	blocks.AddOn2(dst, stride, &l.coefficients[i])
}

// limitCorner removes the coefficient at position 10, if it is the last one. On2 used a transform for only four rows and columns
// for such blocks, and this coefficient is not there. This occurs only in the first versions of VP6.
//
// Parameters:
//   - i: the number of the block.
func (l *layer) limitCorner(i int) {
	if l.largest[i] == 10 {
		l.coefficients[i][blocks.Zigzag[10]] = 0
	}
}
