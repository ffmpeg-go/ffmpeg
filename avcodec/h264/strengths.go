// H.264 video decoder: the strengths of the deblocking filter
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

// Ported to Go from libavcodec/h264_loopfilter.c and h264_slice.c in FFmpeg 9.1.

package h264

import "github.com/avsuite-go/ffmpeg/internal/kernel"

// blockData has the data of the blocks with 4x4 samples in a macroblock, and of the blocks above it and at its left side. The
// reference of a block that does not use a list is listNotUsed.
type blockData struct {
	vectors    [2][5 * cacheWidth]vector
	references [2][5 * cacheWidth]int32 // The numbers of the pictures.
	counts     [5 * cacheWidth]uint8    // The number of coefficients.
}

// strengthTable has the strengths of the edges between rows, and then between columns. The indexes are the direction, the edge
// and the position on the edge. A strength is 2 if a block has coefficients, 1 if the blocks have different motion, or 0.
type strengthTable [2][4][4]uint8

// findStrengths calculates the strengths of all edges of a macroblock with motion.
var findStrengths = kernel.New(findStrengthsPlain)

// findStrengthsPlain is the plain version of [findStrengths].
//
// Parameters:
//   - b: the blocks.
//   - most: the first difference between the rows of two vectors that is too large, in quarters.
//   - hasLists: the slice uses two lists.
//   - to: the output.
func findStrengthsPlain(b *blockData, most int, hasLists bool, to *strengthTable) {
	for y := range 4 {
		for x := range 4 {
			at := cacheFirst + y*cacheWidth + x
			to[0][y][x] = b.strength(at, at-cacheWidth, most, hasLists)
			to[1][x][y] = b.strength(at, at-1, most, hasLists)
		}
	}
}

// strength returns the strength of the edge between two blocks.
//
// Parameters:
//   - i, j: the positions of the blocks.
//   - most, hasLists: refer to [findStrengthsPlain].
func (b *blockData) strength(i, j, most int, hasLists bool) uint8 {
	if b.counts[i]|b.counts[j] != 0 {
		return 2
	}
	// A block that does not use the first list can have all values in its vector.
	unused := b.references[0][i] == listNotUsed && b.references[0][j] == listNotUsed
	// differ compares the motion of the first block with the motion of the second block from the same list or the other list.
	differ := func(list, other int) bool {
		return b.references[list][i] != b.references[other][j] || isFar(b.vectors[list][i], b.vectors[other][j], most)
	}
	if !hasLists {
		return uint8(boolInt(!unused && differ(0, 0)))
	}
	// The blocks can use the same pictures from different lists.
	return uint8(boolInt((!unused && differ(0, 0) || differ(1, 1)) && (differ(0, 1) || differ(1, 0))))
}

// isFar tells if two vectors are different by one sample or more.
//
// Parameters:
//   - a, b: the vectors.
//   - most: refer to [findStrengthsPlain].
func isFar(a, b vector, most int) bool {
	x, y := int(a.x)-int(b.x), int(a.y)-int(b.y)
	return uint(x+3) >= 7 || uint(y+most-1) >= uint(2*most-1)
}
