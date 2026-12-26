// Codes with a variable length in MPEG-1 and MPEG-2 video
// Copyright (c) 2000, 2001 Fabrice Bellard
// Copyright (c) 2002-2013 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libavcodec/mpeg12data.c and libavcodec/mpeg12.c in FFmpeg 9.1.

package mpegvideo

import (
	"slices"

	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// Code is a code with a variable length.
type Code struct {
	Bits   uint16
	Length uint8
}

// ZigzagOrder is the usual order of the coefficients.
var ZigzagOrder = [64]uint8{
	0, 1, 8, 16, 9, 2, 3, 10, 17, 24, 32, 25, 18, 11, 4, 5, 12, 19, 26, 33, 40, 48, 41, 34, 27, 20, 13, 6, 7, 14, 21, 28, 35,
	42, 49, 56, 57, 50, 43, 36, 29, 22, 15, 23, 30, 37, 44, 51, 58, 59, 52, 45, 38, 31, 39, 46, 53, 60, 61, 54, 47, 55, 62,
	63,
}

// AlternateOrder is the order of the coefficients for interlaced pictures.
var AlternateOrder = [64]uint8{
	0, 8, 16, 24, 1, 9, 2, 10, 17, 25, 32, 40, 48, 56, 57, 49, 41, 33, 26, 18, 3, 11, 4, 12, 19, 27, 34, 42, 50, 58, 35, 43,
	51, 59, 20, 28, 5, 13, 6, 14, 21, 29, 36, 44, 52, 60, 37, 45, 53, 61, 22, 30, 7, 15, 23, 31, 38, 46, 54, 62, 39, 47, 55,
	63,
}

// IntraMatrix is the usual matrix for intra blocks. The matrix for other blocks has the value 16 for all coefficients.
var IntraMatrix = [64]uint16{
	8, 16, 19, 22, 26, 27, 29, 34, 16, 16, 22, 24, 27, 29, 34, 37, 19, 22, 26, 27, 29, 34, 34, 38, 22, 22, 26, 27, 29, 34, 37,
	40, 22, 26, 27, 29, 32, 35, 40, 48, 26, 27, 29, 32, 35, 40, 48, 58, 26, 27, 29, 34, 38, 46, 56, 69, 27, 29, 35, 38, 46,
	56, 69, 83,
}

// LumaSizeCodes has the codes for the sizes of the mean value of a luma block.
var LumaSizeCodes = [12]Code{
	{4, 3}, {0, 2}, {1, 2}, {5, 3}, {6, 3}, {14, 4}, {30, 5}, {62, 6}, {126, 7}, {254, 8}, {510, 9}, {511, 9},
}

// ChromaSizeCodes has the codes for the sizes of the mean value of a chroma block.
var ChromaSizeCodes = [12]Code{
	{0, 2}, {1, 2}, {2, 2}, {6, 3}, {14, 4}, {30, 5}, {62, 6}, {126, 7}, {254, 8}, {510, 9}, {1022, 10}, {1023, 10},
}

// CoefficientCount is the number of coefficients that have a code. The code after them starts a coefficient without a code, and
// the last code is the end of the block.
const CoefficientCount = 111

// CoefficientCodes has the codes for the coefficients. Refer to [CoefficientRuns].
var CoefficientCodes = [CoefficientCount + 2]Code{
	{3, 2}, {4, 4}, {5, 5}, {6, 7}, {38, 8}, {33, 8}, {10, 10}, {29, 12}, {24, 12}, {19, 12}, {16, 12}, {26, 13}, {25, 13},
	{24, 13}, {23, 13}, {31, 14}, {30, 14}, {29, 14}, {28, 14}, {27, 14}, {26, 14}, {25, 14}, {24, 14}, {23, 14}, {22, 14},
	{21, 14}, {20, 14}, {19, 14}, {18, 14}, {17, 14}, {16, 14}, {24, 15}, {23, 15}, {22, 15}, {21, 15}, {20, 15}, {19, 15},
	{18, 15}, {17, 15}, {16, 15}, {3, 3}, {6, 6}, {37, 8}, {12, 10}, {27, 12}, {22, 13}, {21, 13}, {31, 15}, {30, 15},
	{29, 15}, {28, 15}, {27, 15}, {26, 15}, {25, 15}, {19, 16}, {18, 16}, {17, 16}, {16, 16}, {5, 4}, {4, 7}, {11, 10},
	{20, 12}, {20, 13}, {7, 5}, {36, 8}, {28, 12}, {19, 13}, {6, 5}, {15, 10}, {18, 12}, {7, 6}, {9, 10}, {18, 13}, {5, 6},
	{30, 12}, {20, 16}, {4, 6}, {21, 12}, {7, 7}, {17, 12}, {5, 7}, {17, 13}, {39, 8}, {16, 13}, {35, 8}, {26, 16}, {34, 8},
	{25, 16}, {32, 8}, {24, 16}, {14, 10}, {23, 16}, {13, 10}, {22, 16}, {8, 10}, {21, 16}, {31, 12}, {26, 12}, {25, 12},
	{23, 12}, {22, 12}, {31, 13}, {30, 13}, {29, 13}, {28, 13}, {27, 13}, {31, 16}, {30, 16}, {29, 16}, {28, 16}, {27, 16},
	{1, 6}, {2, 2},
}

// IntraCoefficientCodes has the codes for the coefficients of intra blocks in MPEG-2.
var IntraCoefficientCodes = [CoefficientCount + 2]Code{
	{2, 2}, {6, 3}, {7, 4}, {28, 5}, {29, 5}, {5, 6}, {4, 6}, {123, 7}, {124, 7}, {35, 8}, {34, 8}, {250, 8}, {251, 8},
	{254, 8}, {255, 8}, {31, 14}, {30, 14}, {29, 14}, {28, 14}, {27, 14}, {26, 14}, {25, 14}, {24, 14}, {23, 14}, {22, 14},
	{21, 14}, {20, 14}, {19, 14}, {18, 14}, {17, 14}, {16, 14}, {24, 15}, {23, 15}, {22, 15}, {21, 15}, {20, 15}, {19, 15},
	{18, 15}, {17, 15}, {16, 15}, {2, 3}, {6, 5}, {121, 7}, {39, 8}, {32, 8}, {22, 13}, {21, 13}, {31, 15}, {30, 15},
	{29, 15}, {28, 15}, {27, 15}, {26, 15}, {25, 15}, {19, 16}, {18, 16}, {17, 16}, {16, 16}, {5, 5}, {7, 7}, {252, 8},
	{12, 10}, {20, 13}, {7, 5}, {38, 8}, {28, 12}, {19, 13}, {6, 6}, {253, 8}, {18, 12}, {7, 6}, {4, 9}, {18, 13}, {6, 7},
	{30, 12}, {20, 16}, {4, 7}, {21, 12}, {5, 7}, {17, 12}, {120, 7}, {17, 13}, {122, 7}, {16, 13}, {33, 8}, {26, 16},
	{37, 8}, {25, 16}, {36, 8}, {24, 16}, {5, 9}, {23, 16}, {7, 9}, {22, 16}, {13, 10}, {21, 16}, {31, 12}, {26, 12},
	{25, 12}, {23, 12}, {22, 12}, {31, 13}, {30, 13}, {29, 13}, {28, 13}, {27, 13}, {31, 16}, {30, 16}, {29, 16}, {28, 16},
	{27, 16}, {1, 6}, {6, 4},
}

// CoefficientRuns has the number of zeros before the coefficient for each code.
var CoefficientRuns = [CoefficientCount]uint8{
	0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1,
	1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 2, 2, 2, 2, 2, 3, 3, 3, 3, 4, 4, 4, 5, 5, 5, 6, 6, 6, 7, 7, 8, 8, 9, 9,
	10, 10, 11, 11, 12, 12, 13, 13, 14, 14, 15, 15, 16, 16, 17, 18, 19, 20, 21, 22, 23, 24, 25, 26, 27, 28, 29, 30, 31,
}

// CoefficientLevels has the absolute coefficient for each code.
var CoefficientLevels = [CoefficientCount]uint8{
	1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20, 21, 22, 23, 24, 25, 26, 27, 28, 29, 30, 31, 32, 33,
	34, 35, 36, 37, 38, 39, 40, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 1, 2, 3, 4, 5, 1, 2, 3, 4, 1,
	2, 3, 1, 2, 3, 1, 2, 3, 1, 2, 1, 2, 1, 2, 1, 2, 1, 2, 1, 2, 1, 2, 1, 2, 1, 2, 1, 2, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1,
	1, 1,
}

// SkipCodes has the codes for the number of macroblocks without data. The code 33 is for 33 or more.
var SkipCodes = [34]Code{
	{1, 1}, {3, 3}, {2, 3}, {3, 4}, {2, 4}, {3, 5}, {2, 5}, {7, 7}, {6, 7}, {11, 8}, {10, 8}, {9, 8}, {8, 8}, {7, 8}, {6, 8},
	{23, 10}, {22, 10}, {21, 10}, {20, 10}, {19, 10}, {18, 10}, {35, 11}, {34, 11}, {33, 11}, {32, 11}, {31, 11}, {30, 11},
	{29, 11}, {28, 11}, {27, 11}, {26, 11}, {25, 11}, {24, 11}, {8, 11},
}

// PatternCodes has the codes for the set of blocks that have coefficients.
var PatternCodes = [64]Code{
	{1, 9}, {11, 5}, {9, 5}, {13, 6}, {13, 4}, {23, 7}, {19, 7}, {31, 8}, {12, 4}, {22, 7}, {18, 7}, {30, 8}, {19, 5},
	{27, 8}, {23, 8}, {19, 8}, {11, 4}, {21, 7}, {17, 7}, {29, 8}, {17, 5}, {25, 8}, {21, 8}, {17, 8}, {15, 6}, {15, 8},
	{13, 8}, {3, 9}, {15, 5}, {11, 8}, {7, 8}, {7, 9}, {10, 4}, {20, 7}, {16, 7}, {28, 8}, {14, 6}, {14, 8}, {12, 8}, {2, 9},
	{16, 5}, {24, 8}, {20, 8}, {16, 8}, {14, 5}, {10, 8}, {6, 8}, {6, 9}, {18, 5}, {26, 8}, {22, 8}, {18, 8}, {13, 5}, {9, 8},
	{5, 8}, {5, 9}, {12, 5}, {8, 8}, {4, 8}, {4, 9}, {7, 3}, {10, 5}, {8, 5}, {12, 6},
}

// VectorCodes has the codes for the absolute differences of vectors. MPEG-1 and MPEG-2 use only the first 17 codes.
var VectorCodes = [33]Code{
	{1, 1}, {1, 2}, {1, 3}, {1, 4}, {3, 6}, {5, 7}, {4, 7}, {3, 7}, {11, 9}, {10, 9}, {9, 9}, {17, 10}, {16, 10}, {15, 10},
	{14, 10}, {13, 10}, {12, 10}, {11, 10}, {10, 10}, {9, 10}, {8, 10}, {7, 10}, {6, 10}, {5, 10}, {4, 10}, {7, 11}, {6, 11},
	{5, 11}, {4, 11}, {3, 11}, {2, 11}, {3, 12}, {2, 12},
}

// NonLinearScales has the second scale of the quantizer in MPEG-2.
var NonLinearScales = [32]int{
	0, 1, 2, 3, 4, 5, 6, 7, 8, 10, 12, 14, 16, 18, 20, 22, 24, 28, 32, 36, 40, 44, 48, 52, 56, 64, 72, 80, 88, 96, 104, 112,
}

// newBook makes the table to read codes. The symbol of a code is its index.
//
// Parameters:
//   - size: refer to [bitio.NewVLC].
//   - codes: the codes.
//   - more: codes with a different symbol.
func newBook(size int, codes []Code, more ...bitio.Code) *bitio.VLC {
	for i, c := range codes {
		more = append(more, bitio.Code{Bits: uint32(c.Bits), Length: int(c.Length), Symbol: int32(i)})
	}
	return bitio.MustVLC(size, more)
}

// These are the special values of a symbol in skipBook.
const (
	skipMore = 33 // Add 33 macroblocks. One more code follows.
	stuffing = 34 // It has no meaning. One more code follows.
	sliceEnd = 35
)

// These are the tables for the parts of a macroblock before its coefficients.
var (
	lumaSizeBook   = newBook(9, LumaSizeCodes[:])
	chromaSizeBook = newBook(9, ChromaSizeCodes[:])
	patternBook    = newBook(9, PatternCodes[:])
	vectorBook     = newBook(8, VectorCodes[:17])
	skipBook       = newBook(9, SkipCodes[:],
		bitio.Code{Bits: 15, Length: 11, Symbol: stuffing}, bitio.Code{Bits: 0, Length: 8, Symbol: sliceEnd})
)

// macroblockType has the properties of a macroblock.
type macroblockType uint8

const (
	typeForward   macroblockType = 1 << iota // It uses the previous reference picture.
	typeBackward                             // It uses the next reference picture.
	typeIntra                                // It uses no other picture.
	typePattern                              // The stream has the set of blocks with coefficients.
	typeQuantizer                            // The stream has a new quantizer.
	typeZero                                 // The vector is zero, and it is not in the stream.
)

// These are the codes for the types of the macroblocks in P and B pictures.
var (
	forwardTypeCodes = []bitio.Code{
		{Bits: 3, Length: 5, Symbol: int32(typeIntra)},
		{Bits: 1, Length: 2, Symbol: int32(typeForward | typePattern | typeZero)},
		{Bits: 1, Length: 3, Symbol: int32(typeForward)},
		{Bits: 1, Length: 1, Symbol: int32(typeForward | typePattern)},
		{Bits: 1, Length: 6, Symbol: int32(typeQuantizer | typeIntra)},
		{Bits: 1, Length: 5, Symbol: int32(typeQuantizer | typeForward | typePattern | typeZero)},
		{Bits: 2, Length: 5, Symbol: int32(typeQuantizer | typeForward | typePattern)},
	}
	bidirectionalTypeCodes = []bitio.Code{
		{Bits: 3, Length: 5, Symbol: int32(typeIntra)},
		{Bits: 2, Length: 3, Symbol: int32(typeBackward)},
		{Bits: 3, Length: 3, Symbol: int32(typeBackward | typePattern)},
		{Bits: 2, Length: 4, Symbol: int32(typeForward)},
		{Bits: 3, Length: 4, Symbol: int32(typeForward | typePattern)},
		{Bits: 2, Length: 2, Symbol: int32(typeForward | typeBackward)},
		{Bits: 3, Length: 2, Symbol: int32(typeForward | typeBackward | typePattern)},
		{Bits: 1, Length: 6, Symbol: int32(typeQuantizer | typeIntra)},
		{Bits: 2, Length: 6, Symbol: int32(typeQuantizer | typeBackward | typePattern)},
		{Bits: 3, Length: 6, Symbol: int32(typeQuantizer | typeForward | typePattern)},
		{Bits: 2, Length: 5, Symbol: int32(typeQuantizer | typeForward | typeBackward | typePattern)},
	}

	forwardTypeBook       = bitio.MustVLC(6, slices.Clone(forwardTypeCodes))
	bidirectionalTypeBook = bitio.MustVLC(6, slices.Clone(bidirectionalTypeCodes))
)

// coefficient is the meaning of a code for a coefficient. The sign is not a part of the code.
type coefficient struct {
	step   uint8 // The distance from the last coefficient. A code that is not correct has a distance after the end of the block.
	level  uint8 // The absolute value. Refer also to escapeLevel and endLevel.
	length uint8 // The number of bits.
}

const (
	escapeLevel = 0   // The values after the code are the distance and the coefficient.
	endLevel    = 127 // The block has no more coefficients.
)

// coefficientBook finds the meaning of a code from 16 bits of the stream.
type coefficientBook struct {
	short [512]coefficient  // For values from 1024. The index is the first 9 bits.
	long  [1024]coefficient // For smaller values. No code that is longer than 9 bits has a larger value.
}

// newCoefficientBook makes the table.
//
// Parameters:
//   - codes: the codes for the coefficients.
func newCoefficientBook(codes *[CoefficientCount + 2]Code) *coefficientBook {
	b := &coefficientBook{}
	for _, table := range [][]coefficient{b.short[:], b.long[:]} {
		for i := range table {
			table[i] = coefficient{step: 65, level: 1}
		}
	}
	for i, c := range codes {
		entry := coefficient{length: c.Length}
		switch {
		case i < CoefficientCount:
			entry.step, entry.level = CoefficientRuns[i]+1, CoefficientLevels[i]
		case i == CoefficientCount:
			entry.level = escapeLevel
		default:
			entry.level = endLevel
		}
		first := int(c.Bits) << (16 - c.Length)
		for v := first; v < first+1<<(16-c.Length); v++ {
			if v < len(b.long) {
				b.long[v] = entry
			} else {
				b.short[v>>7] = entry
			}
		}
	}
	return b
}

// These are the tables for the coefficients. The second one is only for intra blocks in MPEG-2.
var coefficientBooks = [2]*coefficientBook{newCoefficientBook(&CoefficientCodes), newCoefficientBook(&IntraCoefficientCodes)}
