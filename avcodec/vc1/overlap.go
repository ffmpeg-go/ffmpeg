// Overlap of intra blocks of VC-1
// Copyright (c) 2011 Mashiat Sarker Shakkhar
// Copyright (c) 2006-2007 Konstantin Shishkov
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

// Ported to Go from libavcodec/vc1_loopfilter.c and libavcodec/vc1dsp.c in FFmpeg 9.1.

package vc1

import "github.com/avsuite-go/ffmpeg/avcodec/blocks"

// coefficients has the blocks of a macroblock. The two blocks of a column are adjacent, thus the order of the luma blocks is 0, 2, 1
// and 3.
type coefficients [6 * 64]int16

// blockStarts has the position of each block in [coefficients].
var blockStarts = [6]int{0, 128, 64, 192, 256, 320}

// block returns a block.
//
// Parameters:
//   - n: the index of the block in the macroblock.
func (c *coefficients) block(n int) *blocks.Block {
	return (*blocks.Block)(c[blockStarts[n]:])
}

// overlap makes the values on the two sides of an edge smooth.
//
// Parameters:
//   - a, b: the two values before the edge.
//   - c, d: the two values after the edge.
//   - round: 4 or 3. The other value for the shift is 7-round.
func overlap(a, b, c, d *int16, round int32) {
	v0, v1, v2, v3 := int32(*a), int32(*b), int32(*c), int32(*d)
	outer, inner := v0-v3, v0-v3+v1-v2
	*a = int16((v0*8 - outer + round) >> 3)
	*b = int16((v1*8 - inner + 7 - round) >> 3)
	*c = int16((v2*8 + inner + round) >> 3)
	*d = int16((v3*8 + outer + 7 - round) >> 3)
}

// overlapRows makes the edge between two rows of blocks smooth.
//
// Parameters:
//   - above, below: the blocks.
func overlapRows(above, below *blocks.Block) {
	for x := range 8 {
		overlap(&above[48+x], &above[56+x], &below[x], &below[8+x], int32(4-x&1))
	}
}

// overlapColumns makes the edge between two columns of blocks smooth.
//
// Parameters:
//   - left, right: the blocks.
//   - leftStride, rightStride: the distance between two rows.
//   - round: refer to overlap. This is for the first row.
//   - alternate: 1 to use the other value for each second row, and 0 if not.
func overlapColumns(left, right []int16, leftStride, rightStride int, round int32, alternate int) {
	for y := range 8 {
		l, r := left[y*leftStride:][:8], right[y*rightStride:][:8]
		value := round
		if y&alternate != 0 {
			value = 7 - round
		}
		overlap(&l[6], &l[7], &r[0], &r[1], value)
	}
}

// overlapLeft makes the edges to the left of the blocks of a macroblock smooth.
//
// Parameters:
//   - left: the macroblock to the left. It is nil for the first column.
//   - c: the macroblock.
//   - leftFields, fields: true if the blocks of the two macroblocks have the rows of one field.
//   - isSelected: tells if the edge to the left of a block must become smooth.
func overlapLeft(left, c *coefficients, leftFields, fields bool, isSelected func(n int) bool) {
	for n := range 6 {
		isInside := n&5 == 1
		if !isInside && left == nil || !isSelected(n) {
			continue
		}
		switch {
		case n > 3:
			overlapColumns(left.block(n)[:], c.block(n)[:], 8, 8, 4, 1)
		case isInside:
			round, alternate := fieldRound(n, fields)
			overlapColumns(c.block(n - 1)[:], c.block(n)[:], 8, 8, round, alternate)
		default:
			// Find the same rows of the frame in the two macroblocks.
			round, alternate := fieldRound(n, leftFields || fields)
			a, leftStride := left[128+n>>1*64:], 8
			b, stride := c[n>>1*64:], 8
			switch {
			case leftFields && !fields:
				b, stride = c[n>>1*8:], 16
			case fields && !leftFields:
				a, leftStride = left[128+n>>1*8:], 16
			}
			overlapColumns(a, b, leftStride, stride, round, alternate)
		}
	}
}

// fieldRound returns the last two parameters of overlapColumns for a luma block.
//
// Parameters:
//   - n: the index of the block.
//   - isField: true if the rows of the edge are from one field.
func fieldRound(n int, isField bool) (round int32, alternate int) {
	switch {
	case !isField:
		return 4, 1
	case n > 1:
		return 3, 0
	}
	return 4, 0
}

// overlapAbove makes the edges above the blocks of a macroblock smooth.
//
// Parameters:
//   - above: the macroblock above. It is nil for the first row.
//   - c: the macroblock.
//   - isSelected: tells if the edge above a block must become smooth.
func overlapAbove(above, c *coefficients, isSelected func(n int) bool) {
	for n := range 6 {
		switch isInside := n == 2 || n == 3; {
		case !isInside && above == nil || !isSelected(n):
		case isInside:
			overlapRows(c.block(n-2), c.block(n))
		case n > 3:
			overlapRows(above.block(n), c.block(n))
		default:
			overlapRows(above.block(n+2), c.block(n))
		}
	}
}

// coefficientsAt returns the memory for the blocks of a macroblock. There is memory for two rows. It returns nil for a macroblock
// outside of the slice.
//
// Parameters:
//   - x, y: the position of the macroblock.
func (d *decoder) coefficientsAt(x, y int) *coefficients {
	if x < 0 || y < d.startRow {
		return nil
	}
	return &d.coefficients[y&1][x]
}

// overlapMacroblock makes the edges smooth that are complete with the present macroblock. The edges between columns must be smooth
// before the edges between rows, thus the latter wait for the next macroblock.
//
// Parameters:
//   - leftSelected, aboveSelected: tell if the edge to the left of a block, or above it, must become smooth. The position is that of
//     the macroblock in the tables.
func (d *decoder) overlapMacroblock(leftSelected, aboveSelected func(x, n int) bool) {
	left, isFrame := d.coefficientsAt(d.x-1, d.y), d.coding == interlacedFrame
	hasFields := func(position int) bool { return isFrame && d.fieldBlocks.bits[position] != 0 }
	overlapLeft(left, d.coefficientsAt(d.x, d.y), left != nil && hasFields(d.position-1), hasFields(d.position), func(n int) bool {
		return leftSelected(d.x, n)
	})
	if isFrame {
		return
	}
	first, last := max(d.x-1, 0), d.x-1
	if d.x == d.mbWidth-1 {
		last = d.x
	}
	for x := first; x <= last; x++ {
		overlapAbove(d.coefficientsAt(x, d.y-1), d.coefficientsAt(x, d.y), func(n int) bool { return aboveSelected(x, n) })
	}
}

// overlapIntra is overlapMacroblock for intra pictures.
func (d *decoder) overlapIntra() {
	isAll := d.quantizer >= firstOverlapQuantizer || d.overlap == overlapAll
	row := d.position - d.x
	// isSelected tells if the header selects two macroblocks.
	isSelected := func(position, other int, isInside bool) bool {
		bits := d.smoothEdges.bits
		return isAll || bits[position] != 0 && (isInside || bits[other] != 0)
	}
	d.overlapMacroblock(
		func(x, n int) bool { return isSelected(row+x, row+x-1, n&5 == 1) },
		func(x, n int) bool { return isSelected(row+x, row+x-d.mbStride, n&2 != 0) },
	)
}

// overlapInter is overlapMacroblock for pictures that also have macroblocks with motion. It makes the edges between two intra blocks
// smooth.
func (d *decoder) overlapInter() {
	d.overlapMacroblock(
		func(x, n int) bool { return d.isIntraBlock[d.blockAt[n]] && d.isIntraBlock[d.blockAt[n]-1] },
		func(x, n int) bool {
			at, stride := d.blockIndex(x, d.y, n), d.blockStrides[n]
			return d.isIntraBlock[at] && d.isIntraBlock[at-stride]
		},
	)
}

// writeBlocks writes the intra blocks of a macroblock.
//
// Parameters:
//   - x, y: the position of the macroblock.
func (d *decoder) writeBlocks(x, y int) {
	c := d.coefficientsAt(x, y)
	write := writeSigned.Best
	if d.writesUnsigned {
		write = blocks.Write.Best
	}
	perField := d.coding == interlacedFrame && d.fieldBlocks.bits[y*d.mbStride+x] != 0
	for n := range 6 {
		if !d.isIntraBlock[d.blockIndex(x, y, n)] {
			continue
		}
		dst, stride := d.blockTarget(x, y, n, perField)
		write(dst, stride, c.block(n))
	}
}

// blockTarget returns the pixels of a block, and the distance between two rows.
//
// Parameters:
//   - x, y: the position of the macroblock.
//   - n: the index of the block in the macroblock.
//   - perField: true if the luma blocks have the rows of one field.
func (d *decoder) blockTarget(x, y, n int, perField bool) (dst []byte, stride int) {
	t, column, row := d.blockPlace(x, y, n)
	if n > 3 || !perField {
		return t.pix[row*t.stride+column:], t.stride
	}
	return t.pix[(16*y+n>>1)*t.stride+column:], 2 * t.stride
}
