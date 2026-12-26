// Filters of VC-1 for the edges of blocks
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

import "github.com/avsuite-go/ffmpeg/internal/kernel"

// smoothColumn makes the pixels on the two sides of an edge smooth, at one position of the edge. It tells if the filter is
// necessary there.
//
// Parameters:
//   - pix: the pixels.
//   - at: the first pixel after the edge.
//   - step: the distance between two pixels across the edge.
//   - strength: the quantizer.
func smoothColumn(pix []byte, at, step int, strength int32) bool {
	// difference returns the absolute value of a filter that finds the size of an edge.
	difference := func(a, b, c, d byte) (size int32, isNegative bool) {
		v := (2*(int32(a)-int32(d)) - 5*(int32(b)-int32(c)) + 4) >> 3
		return max(v, -v), v < 0
	}
	p := pix[at-4*step : at+3*step+1]
	center, isNegative := difference(p[2*step], p[3*step], p[4*step], p[5*step])
	if center >= strength {
		return false
	}
	before, _ := difference(p[0], p[step], p[2*step], p[3*step])
	after, _ := difference(p[4*step], p[5*step], p[6*step], p[7*step])
	least := min(before, after)
	if least >= center {
		return false
	}
	gap := int32(p[3*step]) - int32(p[4*step])
	limit := max(gap, -gap) >> 1
	if limit == 0 {
		return false
	}
	if isNegative != (gap < 0) {
		change := min(5*(center-least)>>3, limit)
		if gap < 0 {
			change = -change
		}
		p[3*step] = clipByte(int32(p[3*step]) - change)
		p[4*step] = clipByte(int32(p[4*step]) + change)
	}
	return true
}

// smoothEdge filters an edge between two blocks. The third of four pixels tells if the filter is necessary for the others.
//
// Parameters:
//   - pix: the pixels.
//   - at: the first pixel after the edge.
//   - along: the distance between two pixels along the edge.
//   - across: the distance between two pixels across the edge.
//   - length: the number of pixels along the edge. This is a multiple of four.
//   - strength: the quantizer.
func smoothEdge(pix []byte, at, along, across, length int, strength int32) {
	for ; length > 0; length -= 4 {
		if smoothColumn(pix, at+2*along, across, strength) {
			smoothColumn(pix, at, across, strength)
			smoothColumn(pix, at+along, across, strength)
			smoothColumn(pix, at+3*along, across, strength)
		}
		at += 4 * along
	}
}

// These functions filter an edge. Refer to smoothEdge for the parameters.
var (
	smoothRows = kernel.New(func(pix []byte, at, stride, width int, strength int32) {
		smoothEdge(pix, at, 1, stride, width, strength)
	})
	smoothColumns = kernel.New(func(pix []byte, at, stride, height int, strength int32) {
		smoothEdge(pix, at, stride, 1, height, strength)
	})
)

// target is a plane of the picture that the decoder makes. For a field, it has only the rows of this field.
type target struct {
	pix    []byte
	stride int
}

// smoothRow filters the edge above a row.
//
// Parameters:
//   - x, y: the first pixel below the edge.
//   - width: the number of columns.
//   - step: the distance between two rows, in rows of the plane.
//   - strength: the quantizer.
func (t *target) smoothRow(x, y, width, step int, strength int32) {
	smoothRows.Best(t.pix, y*t.stride+x, step*t.stride, width, strength)
}

// smoothColumn filters the edge to the left of a column.
//
// Parameters: refer to smoothRow. The height is the number of rows.
func (t *target) smoothColumn(x, y, height, step int, strength int32) {
	smoothColumns.Best(t.pix, y*t.stride+x, step*t.stride, height, strength)
}

// edgeFilter has the two steps of a filter for the edges of macroblocks. The first step is for the edges between rows, and the
// second step for the edges between columns. A macroblock waits for the ones below it and to the right, because their pixels must be
// complete.
type edgeFilter struct {
	rows, columns           func(d *decoder, x, y int)
	rowsBehind, rowsLeft    int // How far the first step is behind the decoding, in rows and columns of macroblocks.
	columnsBehind, lastLeft int // The same for the second step.
}

// These are the filters for the types of pictures.
var (
	intraFilter = edgeFilter{(*decoder).filterIntraRows, (*decoder).filterIntraColumns, 1, 1, 2, 1}
	interFilter = edgeFilter{(*decoder).filterInterRows, (*decoder).filterInterColumns, 2, 1, 2, 2}
	frameFilter = edgeFilter{(*decoder).filterFrameRows, (*decoder).filterFrameColumns, 1, 1, 2, 2}
	fieldFilter = edgeFilter{(*decoder).filterFieldRows, (*decoder).filterFieldColumns, 1, 0, 1, 1}
)

// trail does a step for the macroblocks that wait for the present row. After an error, a part of the row is absent.
//
// Parameters:
//   - behind: how far the step is behind the decoding, in rows of macroblocks.
//   - left: the same in columns.
//   - count: the number of complete macroblocks in the present row.
//   - step: does the work for one macroblock.
func (d *decoder) trail(behind, left, count int, step func(d *decoder, x, y int)) {
	if count < d.mbWidth {
		count -= left
	}
	last := d.y - behind
	if d.y == d.endRow-1 {
		last = d.y
	}
	for y := max(d.y-behind, d.startRow); y <= last; y++ {
		for x := range count {
			step(d, x, y)
		}
	}
}

// filterEdges filters the macroblocks that wait for the present row.
//
// Parameters:
//   - f: the filter.
//   - count: the number of complete macroblocks in the present row.
func (d *decoder) filterEdges(f *edgeFilter, count int) {
	d.trail(f.rowsBehind, f.rowsLeft, count, f.rows)
	d.trail(f.columnsBehind, f.lastLeft, count, f.columns)
}

// strength returns the quantizer of the picture for the filters.
func (d *decoder) strength() int32 { return int32(d.header.quantizer) }

// filterIntraRows filters the edges above the blocks of an intra macroblock.
//
// Parameters:
//   - x, y: the position of the macroblock.
func (d *decoder) filterIntraRows(x, y int) {
	luma, strength := &d.targets[0], d.strength()
	isFirst := y == d.startRow
	if d.coding != interlacedFrame {
		if !isFirst {
			luma.smoothRow(16*x, 16*y, 16, 1, strength)
			d.targets[1].smoothRow(8*x, 8*y, 8, 1, strength)
			d.targets[2].smoothRow(8*x, 8*y, 8, 1, strength)
		}
		luma.smoothRow(16*x, 16*y+8, 16, 1, strength)
		return
	}
	// Each field has its own edges.
	for field := range 2 {
		if !isFirst {
			luma.smoothRow(16*x, 16*y+field, 16, 2, strength)
			d.targets[1].smoothRow(8*x, 8*y+field, 8, 2, strength)
			d.targets[2].smoothRow(8*x, 8*y+field, 8, 2, strength)
		}
		if d.fieldBlocks.bits[y*d.mbStride+x] == 0 {
			luma.smoothRow(16*x, 16*y+8+field, 16, 2, strength)
		}
	}
}

// filterIntraColumns filters the edges to the left of the blocks of an intra macroblock.
//
// Parameters:
//   - x, y: the position of the macroblock.
func (d *decoder) filterIntraColumns(x, y int) {
	strength := d.strength()
	fields := 1
	if d.coding == interlacedFrame {
		fields = 2
	}
	for field := range fields {
		if x > 0 {
			d.targets[0].smoothColumn(16*x, 16*y+field, 16/fields, fields, strength)
			d.targets[1].smoothColumn(8*x, 8*y+field, 8/fields, fields, strength)
			d.targets[2].smoothColumn(8*x, 8*y+field, 8/fields, fields, strength)
		}
		d.targets[0].smoothColumn(16*x+8, 16*y+field, 16/fields, fields, strength)
	}
}

// information has the properties of a macroblock that the filters use.
type information struct {
	residue
	chroma vector // The vector of the chroma blocks.
}

// blockPlace returns the plane and the position of a block.
//
// Parameters:
//   - x, y: the position of the macroblock.
//   - n: the index of the block in the macroblock.
func (d *decoder) blockPlace(x, y, n int) (t *target, column, row int) {
	if n < 4 {
		return &d.targets[0], 16*x + n&1*8, 16*y + n>>1*8
	}
	return &d.targets[n-3], 8 * x, 8 * y
}

// hasSameMotion tells if two blocks have the same vector.
//
// Parameters:
//   - n: the index of the first block.
//   - a, b: the macroblocks.
//   - at, other: the positions of the blocks in the tables.
func (d *decoder) hasSameMotion(n int, a, b *information, at, other int) bool {
	if n > 3 {
		at, other = at+d.halfChroma, other+d.halfChroma
		return a.chroma == b.chroma && (d.coding != twoFields || d.opposite[0][at] == d.opposite[0][other])
	}
	at, other = at+d.halfLuma, other+d.halfLuma
	vectors := d.current.vectors[0]
	return vectors[at] == vectors[other] && (d.coding != twoFields || d.opposite[0][at] == d.opposite[0][other])
}

// filterInterRows filters the edges below the blocks of a macroblock, and the edges in the blocks.
//
// Parameters:
//   - x, y: the position of the macroblock.
func (d *decoder) filterInterRows(x, y int) {
	position, strength := y*d.mbStride+x, d.strength()
	info := &d.information[position]
	for n := range 6 {
		t, column, row := d.blockPlace(x, y, n)
		coded := info.quarters >> (4 * n) & 0xF
		if n < 2 || y != d.endRow-1 {
			below, blockBelow := info, n+2
			if n > 1 {
				below = &d.information[position+d.mbStride]
				if blockBelow = n; n < 4 {
					blockBelow = n - 2
				}
			}
			at := d.blockIndex(x, y, n)
			stride := d.blockStride
			if n > 3 {
				stride = d.mbStride
			}
			if (info.intra>>n|below.intra>>blockBelow)&1 != 0 || !d.hasSameMotion(n, info, below, at, at+stride) {
				t.smoothRow(column, row+8, 8, 1, strength)
			} else {
				edges := coded | below.quarters>>(4*blockBelow)>>2&3
				if edges&1 != 0 {
					t.smoothRow(column+4, row+8, 4, 1, strength)
				}
				if edges&2 != 0 {
					t.smoothRow(column, row+8, 4, 1, strength)
				}
			}
		}
		if s := split(info.splits >> (4 * n) & 0xF); s == split4x4 || s == split8x4 {
			if coded&5 != 0 {
				t.smoothRow(column+4, row+4, 4, 1, strength)
			}
			if coded&10 != 0 {
				t.smoothRow(column, row+4, 4, 1, strength)
			}
		}
	}
}

// filterInterColumns filters the edges to the right of the blocks of a macroblock, and the edges in the blocks.
//
// Parameters:
//   - x, y: the position of the macroblock.
func (d *decoder) filterInterColumns(x, y int) {
	position, strength := y*d.mbStride+x, d.strength()
	info := &d.information[position]
	for n := range 6 {
		t, column, row := d.blockPlace(x, y, n)
		coded := info.quarters >> (4 * n) & 0xF
		if n&5 == 0 || x != d.mbWidth-1 {
			right, blockRight := info, n+1
			if n&5 != 0 {
				right = &d.information[position+1]
				if blockRight = n; n < 4 {
					blockRight = n - 1
				}
			}
			at := d.blockIndex(x, y, n)
			if (info.intra>>n|right.intra>>blockRight)&1 != 0 || !d.hasSameMotion(n, info, right, at, at+1) {
				t.smoothColumn(column+8, row, 8, 1, strength)
			} else {
				edges := coded | right.quarters>>(4*blockRight)>>1&5
				if edges&1 != 0 {
					t.smoothColumn(column+8, row+4, 4, 1, strength)
				}
				if edges&4 != 0 {
					t.smoothColumn(column+8, row, 4, 1, strength)
				}
			}
		}
		if s := split(info.splits >> (4 * n) & 0xF); s == split4x4 || s == split4x8 {
			if coded&3 != 0 {
				t.smoothColumn(column+4, row+4, 4, 1, strength)
			}
			if coded&12 != 0 {
				t.smoothColumn(column+4, row, 4, 1, strength)
			}
		}
	}
}

// filterFrameRows is [decoder.filterInterRows] for interlaced frames.
//
// Parameters: refer to filterInterRows.
func (d *decoder) filterFrameRows(x, y int) {
	position, strength := y*d.mbStride+x, d.strength()
	isFirst, isLast := y == d.startRow, y == d.endRow-1
	hasFieldBlocks := d.fieldBlocks.bits[position] != 0
	for n := range 6 {
		t, column, row := d.blockPlace(x, y, n)
		s := split(d.information[position].splits >> (4 * n) & 0xF)
		isSplit := s == split4x4 || s == split8x4
		if n < 4 && hasFieldBlocks {
			// The upper blocks have the rows of the top field, and the others the rows of the bottom field.
			first := 16*y + n>>1
			if isSplit {
				t.smoothRow(column, first+8, 8, 2, strength)
			}
			if !isLast {
				t.smoothRow(column, first+16, 8, 2, strength)
			}
			continue
		}
		if n > 1 && isLast {
			continue
		}
		if isSplit && !(isFirst && (n < 2 || n > 3)) {
			t.smoothRow(column, row+4, 8, 2, strength)
			t.smoothRow(column, row+5, 8, 2, strength)
		}
		t.smoothRow(column, row+8, 8, 2, strength)
		t.smoothRow(column, row+9, 8, 2, strength)
	}
}

// filterFrameColumns is [decoder.filterInterColumns] for interlaced frames.
//
// Parameters: refer to filterInterColumns.
func (d *decoder) filterFrameColumns(x, y int) {
	position, strength := y*d.mbStride+x, d.strength()
	hasFieldBlocks := d.fieldBlocks.bits[position] != 0
	for n := range 6 {
		t, column, row := d.blockPlace(x, y, n)
		s := split(d.information[position].splits >> (4 * n) & 0xF)
		isSplit := s == split4x4 || s == split4x8
		hasNext := x != d.mbWidth-1 || n&5 == 0
		if n < 4 && hasFieldBlocks {
			first := 16*y + n>>1
			if isSplit {
				t.smoothColumn(column+4, first, 8, 2, strength)
			}
			if hasNext {
				t.smoothColumn(column+8, first, 8, 2, strength)
			}
			continue
		}
		if isSplit {
			t.smoothColumn(column+4, row, 4, 2, strength)
			t.smoothColumn(column+4, row+1, 4, 2, strength)
		}
		if hasNext {
			t.smoothColumn(column+8, row, 4, 2, strength)
			t.smoothColumn(column+8, row+1, 4, 2, strength)
		}
	}
}

// filterFieldRows is [decoder.filterInterRows] for the fields of B-pictures.
//
// Parameters: refer to filterInterRows.
func (d *decoder) filterFieldRows(x, y int) {
	info, strength := &d.information[y*d.mbStride+x], d.strength()
	for n := range 6 {
		t, column, row := d.blockPlace(x, y, n)
		if n < 2 || y != d.endRow-1 {
			t.smoothRow(column, row+8, 8, 1, strength)
		}
		if s := split(info.splits >> (4 * n) & 0xF); s == split4x4 || s == split8x4 {
			coded := info.quarters >> (4 * n) & 0xF
			coded |= coded >> 2
			if coded&1 != 0 {
				t.smoothRow(column+4, row+4, 4, 1, strength)
			}
			if coded&2 != 0 {
				t.smoothRow(column, row+4, 4, 1, strength)
			}
		}
	}
}

// filterFieldColumns is [decoder.filterInterColumns] for the fields of B-pictures.
//
// Parameters: refer to filterInterColumns.
func (d *decoder) filterFieldColumns(x, y int) {
	info, strength := &d.information[y*d.mbStride+x], d.strength()
	for n := range 6 {
		t, column, row := d.blockPlace(x, y, n)
		if n&5 == 0 || x != d.mbWidth-1 {
			t.smoothColumn(column+8, row, 8, 1, strength)
		}
		if s := split(info.splits >> (4 * n) & 0xF); s == split4x4 || s == split4x8 {
			coded := info.quarters >> (4 * n) & 0xF
			coded |= coded >> 1
			if coded&1 != 0 {
				t.smoothColumn(column+4, row+4, 4, 1, strength)
			}
			if coded&4 != 0 {
				t.smoothColumn(column+4, row, 4, 1, strength)
			}
		}
	}
}
