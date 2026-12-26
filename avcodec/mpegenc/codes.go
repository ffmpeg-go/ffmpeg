// Codes with a variable length
// Copyright (c) 2000, 2001 Fabrice Bellard
// Copyright (c) 2002-2004 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libavcodec/mpeg12enc.c, libavcodec/ituh263enc.c, and libavcodec/mpeg4videoenc.c in FFmpeg 9.1.

package mpegenc

import (
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avcodec/mpegtables"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// writeMean writes the difference of two mean values.
//
// Parameters:
//   - w: the output.
//   - codes: the codes for the size of the difference.
//   - difference: the difference.
//
// It returns the size of the difference in bits.
func writeMean(w *bitio.Writer, codes []mpegtables.Code, difference int) (size int) {
	size = bits.Len(uint(absolute(difference)))
	if difference < 0 {
		difference--
	}
	codes[size].Write(w)
	w.Bits(size, uint32(difference))
	return size
}

// writeVector writes the difference of two vectors.
//
// Parameters:
//   - w: the output.
//   - v: the difference.
//   - code: the code for the range of the vectors.
//   - size: the number of bits of a difference if the code is 1. This number is different for each format.
func writeVector(w *bitio.Writer, v point, code, size int) {
	extra := code - 1 // The number of bits after the code.
	unused := 64 - size - extra
	for _, value := range [2]int{v.x, v.y} {
		// Large differences continue at the other end of the range.
		value = value << unused >> unused
		if value == 0 {
			mpegtables.VectorCodes[0].Write(w)
			continue
		}
		rest := absolute(value) - 1
		mpegtables.VectorCodes[rest>>extra+1].Write(w)
		w.Flag(value < 0)
		w.Bits(extra, uint32(rest))
	}
}

// setVectorCosts calculates the number of bits for each difference of vectors.
//
// Parameters:
//   - table: gets the results.
//   - size: refer to [writeVector].
//   - estimate: returns the cost of a difference that is too large for the bitstream. Its parameter is the index of the code.
func setVectorCosts(table *vectorCostTable, size int, estimate func(index int) int) {
	count := 1<<(size-1) + 1
	for code := 1; code <= maxCode; code++ {
		costs, extra := &table[code], code-1
		costs[maxDistance] = 1
		for distance := 1; distance <= maxDistance; distance++ {
			index, cost := (distance-1)>>extra+1, 0
			if index < count {
				cost = int(mpegtables.VectorCodes[index].Length) + 1 + extra
			} else {
				cost = estimate(index) + extra
			}
			costs[maxDistance+distance], costs[maxDistance-distance] = uint8(cost), uint8(cost)
		}
	}
}

// vectorCostTable has the number of bits for each code of the range and each difference of vectors.
type vectorCostTable [maxCode + 1][2*maxDistance + 1]uint8
