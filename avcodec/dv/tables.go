// Tables for DV video
// Copyright (c) 2002 Fabrice Bellard
// Copyright (c) 2004 Roman Shaposhnik
// Copyright (c) 2006 Daniel Maas <dmaas@maasdigital.com>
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

// Ported to Go from libavcodec/dvdata.c and libavcodec/dvdec.c in FFmpeg 9.1.

package dv

import (
	"sync"

	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// fieldOrder has the positions of the coefficients in a block with two fields.
var fieldOrder = [64]uint8{
	0, 8, 1, 9, 16, 24, 2, 10, 17, 25, 32, 40, 48, 56, 33, 41, 18, 26, 3, 11, 4, 12, 19, 27, 34, 42, 49, 57, 50, 58, 35, 43,
	20, 28, 5, 13, 6, 14, 21, 29, 36, 44, 51, 59, 52, 60, 37, 45, 22, 30, 7, 15, 23, 31, 38, 46, 53, 61, 54, 62, 39, 47, 55,
	63,
}

// These are the weights of the coefficients.
var (
	weights = [64]uint32{
		32768, 16705, 16705, 17734, 17032, 17734, 18205, 18081, 18081, 18205, 18725, 18562, 19195, 18562, 18725, 19266, 19091,
		19705, 19705, 19091, 19266, 21407, 19643, 20267, 20228, 20267, 19643, 21407, 22725, 21826, 20853, 20806, 20806, 20853,
		21826, 22725, 23170, 23170, 21407, 21400, 21407, 23170, 23170, 24598, 23786, 22018, 22018, 23786, 24598, 25251, 24465,
		22654, 24465, 25251, 25972, 25172, 25172, 25972, 26722, 27969, 26722, 29692, 29692, 31521,
	}
	fieldWeights = [64]uint32{
		32768, 16384, 16705, 16705, 17734, 17734, 17734, 17734, 18081, 18081, 18725, 18725, 21407, 21407, 19091, 19091, 19195,
		19195, 18205, 18205, 18725, 18725, 19705, 19705, 20267, 20267, 21826, 21826, 23170, 23170, 20806, 20806, 20267, 20267,
		19266, 19266, 21407, 21407, 20853, 20853, 21400, 21400, 23786, 23786, 24465, 24465, 22018, 22018, 23170, 23170, 22725,
		22725, 24598, 24598, 24465, 24465, 25172, 25172, 27969, 27969, 25972, 25972, 29692, 29692,
	}
	luma1080 = [64]uint32{
		128, 16, 16, 17, 17, 17, 18, 18, 18, 18, 18, 18, 19, 18, 18, 19, 19, 19, 19, 19, 19, 42, 38, 40, 40, 40, 38, 42, 44,
		43, 41, 41, 41, 41, 43, 44, 45, 45, 42, 42, 42, 45, 45, 48, 46, 43, 43, 46, 48, 49, 48, 44, 48, 49, 101, 98, 98, 101,
		104, 109, 104, 116, 116, 123,
	}
	chroma1080 = [64]uint32{
		128, 16, 16, 17, 17, 17, 25, 25, 25, 25, 26, 25, 26, 25, 26, 26, 26, 27, 27, 26, 26, 42, 38, 40, 40, 40, 38, 42, 44,
		43, 41, 41, 41, 41, 43, 44, 91, 91, 84, 84, 84, 91, 91, 96, 93, 86, 86, 93, 96, 197, 191, 177, 191, 197, 203, 197, 197,
		203, 209, 219, 209, 232, 232, 246,
	}
	luma720 = [64]uint32{
		128, 16, 16, 17, 17, 17, 18, 18, 18, 18, 18, 18, 19, 18, 18, 19, 19, 19, 19, 19, 19, 42, 38, 40, 40, 40, 38, 42, 44,
		43, 41, 41, 41, 41, 43, 44, 68, 68, 63, 63, 63, 68, 68, 96, 92, 86, 86, 92, 96, 98, 96, 88, 96, 98, 202, 196, 196, 202,
		208, 218, 208, 232, 232, 246,
	}
	chroma720 = [64]uint32{
		128, 24, 24, 26, 26, 26, 36, 36, 36, 36, 36, 36, 38, 36, 36, 38, 38, 38, 38, 38, 38, 84, 76, 80, 80, 80, 76, 84, 88,
		86, 82, 82, 82, 82, 86, 88, 182, 182, 168, 168, 168, 182, 182, 192, 186, 192, 172, 186, 192, 394, 382, 354, 382, 394,
		406, 394, 394, 406, 418, 438, 418, 464, 464, 492,
	}
)

// commonCodes has the numbers of zeros and the levels for all codes with 12 bits or less. The codes are in ascending order.
var commonCodes = [][2]uint8{
	{0, 1}, {0, 2}, {127, 0}, {1, 1}, {0, 3}, {0, 4}, {2, 1}, {1, 2}, {0, 5}, {0, 6}, {3, 1}, {4, 1}, {0, 7}, {0, 8}, {5, 1},
	{6, 1}, {2, 2}, {1, 3}, {1, 4}, {0, 9}, {0, 10}, {0, 11}, {7, 1}, {8, 1}, {9, 1}, {10, 1}, {3, 2}, {4, 2}, {2, 3}, {1, 5},
	{1, 6}, {1, 7}, {0, 12}, {0, 13}, {0, 14}, {0, 15}, {0, 16}, {0, 17}, {11, 1}, {12, 1}, {13, 1}, {14, 1}, {5, 2}, {6, 2},
	{3, 3}, {4, 3}, {2, 4}, {2, 5}, {1, 8}, {0, 18}, {0, 19}, {0, 20}, {0, 21}, {0, 22}, {5, 3}, {3, 4}, {3, 5}, {2, 6},
	{1, 9}, {1, 10}, {1, 11}, {0, 0}, {1, 0}, {6, 3}, {4, 4}, {3, 6}, {1, 12}, {1, 13}, {1, 14}, {2, 0}, {3, 0}, {4, 0},
	{5, 0}, {7, 2}, {8, 2}, {9, 2}, {10, 2}, {7, 3}, {8, 3}, {4, 5}, {3, 7}, {2, 7}, {2, 8}, {2, 9}, {2, 10}, {2, 11}, {1, 15},
	{1, 16}, {1, 17},
}

const (
	endRun     = 127 // The number of zeros in the code for the end of a block.
	levelBits  = 9   // A symbol has the level in the lowest bits.
	levelStart = 1 << (levelBits - 1)
	tableBits  = 10
)

// coefficientCodes has the codes for a number of zeros and the level after them. A symbol is the number of zeros plus one, and the
// level plus levelStart.
var coefficientCodes = sync.OnceValue(func() *bitio.VLC {
	var (
		lengths []int8
		symbols []int32
	)
	// add adds a code. If the level is not zero, the last bit is the sign.
	add := func(length int8, run, level int) {
		symbol := (run+1)<<levelBits + levelStart
		if level == 0 {
			lengths, symbols = append(lengths, length), append(symbols, int32(symbol))
			return
		}
		lengths, symbols = append(lengths, length+1, length+1), append(symbols, int32(symbol+level), int32(symbol-level))
	}
	next := 0
	for i, count := range [...]int{0, 1, 1, 4, 4, 4, 8, 16, 16, 7, 8, 20} {
		for _, c := range commonCodes[next:][:count] {
			add(int8(i+1), int(c[0]), int(c[1]))
		}
		next += count
	}
	const runLength, levelLength = 13, 15
	for run := range 64 {
		add(runLength, run, 0)
	}
	// The code for level zero has no sign, but the decoder ignores one more bit. No encoder uses this code.
	add(levelLength+1, 0, 0)
	add(levelLength+1, 0, 0)
	for level := 1; level < levelStart; level++ {
		add(levelLength, 0, level)
	}
	return bitio.MustVLC(tableBits, bitio.CodesFromLengths(lengths, symbols))
})

// factorTable has the factors for the coefficients. The index is the number of the quantizer.
type factorTable [][64]uint32

const (
	quantizers   = 22 // The number of quantizers for frames with standard resolution.
	quantizersHD = 16 // The same for high resolution.
	classes      = 4  // The number of classes of blocks.
)

// standardFactors returns the factors for frames with standard resolution. The table has a part for usual blocks and one for blocks
// with two fields. The same two parts follow with larger factors.
var standardFactors = sync.OnceValue(func() (table factorTable) {
	// These are the shifts of a quantizer for each area of a block. The areas end at these positions.
	shifts := [quantizers][classes]uint8{
		{3, 3, 4, 4}, {3, 3, 4, 4}, {2, 3, 3, 4}, {2, 3, 3, 4}, {2, 2, 3, 3}, {2, 2, 3, 3}, {1, 2, 2, 3}, {1, 2, 2, 3},
		{1, 1, 2, 2}, {1, 1, 2, 2}, {0, 1, 1, 2}, {0, 1, 1, 2}, {0, 0, 1, 1}, {0, 0, 1, 1}, {0, 0, 0, 1},
	}
	ends := [classes]int{6, 21, 43, 64}
	for extra := uint8(1); extra <= 2; extra++ {
		for _, w := range [2]*[64]uint32{&weights, &fieldWeights} {
			for _, shift := range shifts {
				area := 0
				var factors [64]uint32
				for i, v := range w {
					if i == ends[area] {
						area++
					}
					factors[i] = v << (shift[area] + extra)
				}
				table = append(table, factors)
			}
		}
	}
	return table
})

// newHighFactors returns the factors for frames with high resolution. The table has a part for luma and one for chroma, and each
// part has all quantizers for each class.
//
// Parameters:
//   - luma, chroma: the weights.
func newHighFactors(luma, chroma *[64]uint32) (table factorTable) {
	const shift = 9
	steps := [quantizersHD]uint32{1, 1, 2, 3, 4, 5, 6, 7, 8, 16, 18, 20, 22, 24, 28, 52}
	for _, w := range [2]*[64]uint32{luma, chroma} {
		for class := range classes {
			for _, step := range steps {
				var factors [64]uint32
				for i, v := range w {
					factors[i] = step << (class + shift) * v
				}
				table = append(table, factors)
			}
		}
	}
	return table
}

// These are the factors for each size of a frame with high resolution.
var (
	factors1080 = sync.OnceValue(func() factorTable { return newHighFactors(&luma1080, &chroma1080) })
	factors720  = sync.OnceValue(func() factorTable { return newHighFactors(&luma720, &chroma720) })
)
