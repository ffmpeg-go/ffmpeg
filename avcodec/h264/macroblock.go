// Data about the macroblocks of a picture for the H.264 decoder
// Copyright (c) 2003 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libavcodec/h264dec.h and h264_mvpred.h in FFmpeg 9.1.

package h264

// These special values replace the number of a reference.
const (
	listNotUsed  = -1 // The block does not use this list.
	partNotKnown = -2 // The block is outside the slice, or the decoder reads it later.
)

// noOwner is the number of the slice for a macroblock that the decoder did not read.
const noOwner = 0xFFFF

// countNotKnown is the number of coefficients for a block that is outside the slice.
const countNotKnown = 64

// vector is a motion vector. One unit is a quarter of a sample.
type vector struct{ x, y int16 }

// difference is the size of the difference between a vector and its prediction.
type difference [2]uint8

// layout has the positions of the macroblocks in the tables. One column and some rows at the start contain no macroblock,
// thus each macroblock has neighbors in the tables.
type layout struct {
	width, height int // In macroblocks.
	stride        int // The distance between two rows of macroblocks.
	first         int // The position of the first macroblock.
}

// newLayout calculates the positions for a size.
//
// Parameters:
//   - width, height: the size in macroblocks.
func newLayout(width, height int) layout {
	stride := width + 1
	return layout{width, height, stride, 2*stride + 1}
}

// at returns the position of a macroblock.
//
// Parameters:
//   - x, y: the column and the row.
func (l *layout) at(x, y int) int { return l.first + x + y*l.stride }

// size returns the number of positions in the tables.
func (l *layout) size() int { return (l.height + 4) * l.stride }

// motion has the data of a picture that the decoder uses again when it decodes other pictures.
type motion struct {
	types      []blockType
	vectors    [2][][16]vector // 16 vectors for each macroblock, in rows.
	references [2][][4]int8    // One number for each quarter of a macroblock.
	qp         []int8
}

// vectorTable has the vectors and the references of one list in a picture.
type vectorTable struct {
	vectors    [][16]vector
	references [][4]int8
}

// takeTables removes the tables of the vectors, for a different picture. It adds them to a list.
//
// Parameters:
//   - to: the list.
func (m *motion) takeTables(to []vectorTable) []vectorTable {
	for list := range m.vectors {
		if m.vectors[list] != nil {
			to = append(to, vectorTable{m.vectors[list], m.references[list]})
			m.vectors[list], m.references[list] = nil, nil
		}
	}
	return to
}

// grid has the data of the macroblocks that the decoder uses only for the current picture.
type grid struct {
	layout
	owner       []uint16    // The number of the slice.
	counts      [][48]uint8 // The number of coefficients in each block of 4x4 samples.
	coded       []uint16    // The blocks that contain coefficients.
	chromaModes []uint8
	modes       [][8]int8 // The prediction modes of the blocks at the bottom, then at the right side from the bottom.
	differences [2][][8]difference
	directs     [][4]uint8 // The types of the quarters, divided by two.
}

// newGrid makes the tables for a size.
//
// Parameters:
//   - width, height: the size in macroblocks.
func newGrid(width, height int) *grid {
	g := &grid{layout: newLayout(width, height)}
	size := g.size()
	g.owner = make([]uint16, size)
	g.counts = make([][48]uint8, size)
	g.coded = make([]uint16, size)
	g.chromaModes = make([]uint8, size)
	g.modes = make([][8]int8, size)
	g.directs = make([][4]uint8, size)
	for list := range g.differences {
		g.differences[list] = make([][8]difference, size)
	}
	for i := range g.owner {
		g.owner[i] = noOwner
	}
	return g
}

// neighbors has the positions and the types of the macroblocks around the current one. A type of zero shows that the
// macroblock is not in the slice.
type neighbors struct {
	topLeftAt, topAt, topRightAt       int
	leftAt                             [2]int // For the upper and the lower half.
	topLeftType, topType, topRightType blockType
	leftType                           [2]blockType
	leftRows                           *[4]uint8 // The row in the left macroblock for each row of blocks.
	topLeftRow                         int       // The row in the macroblock at the top left.
}

// caches has the data of the blocks in and around the current macroblock.
type caches struct {
	vectors     [2][5 * cacheWidth]vector
	references  [2][5 * cacheWidth]int8
	differences [2][5 * cacheWidth]difference
	directs     [5 * cacheWidth]uint8
	modes       [5 * cacheWidth]int8
	counts      [15 * cacheWidth]uint8
}

// fillCache writes one value to a part of a cache.
//
// Parameters:
//   - cache: the cache, from the first block of the part.
//   - width, height: the size of the part in blocks.
//   - value: the value.
func fillCache[T any](cache []T, width, height int, value T) {
	for y := range height {
		row := cache[y*cacheWidth:][:width]
		for x := range row {
			row[x] = value
		}
	}
}

// boolInt returns one for true.
//
// Parameters:
//   - v: the value.
func boolInt(v bool) int {
	if v {
		return 1
	}
	return 0
}
