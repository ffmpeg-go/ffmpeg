// Tables for VC-1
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

// Ported to Go from libavcodec/vc1data.c in FFmpeg 9.1.

package vc1

import (
	"sync"

	"github.com/avsuite-go/ffmpeg/avcodec/mpegtables"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// firstBits is the size of the first part of the tables for variable-length codes.
const firstBits = 9

// codeTables has the tables for the decoder. The index of a list is the number of the table in the header of the picture.
type codeTables struct {
	planeMode, pair, six        *bitio.VLC
	fourPattern, twoPattern     []*bitio.VLC
	frameModes                  [2][]*bitio.VLC // The index is 1 if macroblocks can have four vectors.
	fieldModes                  [2][]*bitio.VLC
	fieldVectors                [2][]*bitio.VLC // The index is the number of reference fields minus one.
	pattern, interlacedPattern  []*bitio.VLC
	macroblockSplit, blockSplit []*bitio.VLC
	smallPattern, vector        []*bitio.VLC
	intraPattern                *bitio.VLC
	means                       [2][]*bitio.VLC // The second index is 1 for chroma.
	coefficients                [len(coefficientSets)]coefficientTable
}

// newCodeTables makes the tables when a decoder uses them for the first time.
var newCodeTables = sync.OnceValue(func() *codeTables {
	short, long := mpegtables.List[code], mpegtables.ListLong[longCode]
	first, microsoft := &mpegtables.FirstMeanCodes, &mpegtables.MicrosoftMeanCodes
	return &codeTables{
		planeMode:         bitio.MustVLC(4, mpegtables.List(planeModeCodes)),
		pair:              bitio.MustVLC(3, mpegtables.List(pairCodes)),
		six:               newTable(mpegtables.List(sixCodes)),
		fourPattern:       newTables(short, fourPatternCodes[:]),
		twoPattern:        newTables(short, twoPatternCodes[:]),
		frameModes:        [2][]*bitio.VLC{newTables(short, frameModeCodes[:]), newTables(short, frameModeFourCodes[:])},
		fieldModes:        [2][]*bitio.VLC{newTables(short, fieldModeCodes[:]), newTables(short, fieldModeMixedCodes[:])},
		fieldVectors:      [2][]*bitio.VLC{newTables(long, oneFieldVectorCodes[:]), newTables(long, twoFieldVectorCodes[:])},
		pattern:           newTables(short, patternCodes[:]),
		interlacedPattern: newTables(short, interlacedPatternCodes[:]),
		macroblockSplit:   newTables(short, macroblockTransformCodes[:]),
		blockSplit:        newTables(short, blockTransformCodes[:]),
		smallPattern:      newTables(short, smallPatternCodes[:]),
		vector:            newTables(short, vectorCodes[:]),
		intraPattern:      newTable(mpegtables.List(mpegtables.IntraPatternCodes[:])),
		means: [2][]*bitio.VLC{
			newTables(mpegtables.ListLong, [][]mpegtables.LongCode{first[0][:], first[1][:]}),
			newTables(mpegtables.ListLong, [][]mpegtables.LongCode{microsoft[0][:], microsoft[1][:]}),
		},
		coefficients: newCoefficients(),
	}
})

// newTable makes a table for the decoder.
//
// Parameters:
//   - codes: the codes.
func newTable(codes []bitio.Code) *bitio.VLC { return bitio.MustVLC(firstBits, codes) }

// newTables makes a table for each set of codes.
//
// Parameters:
//   - list: gets the codes in the form for a table.
//   - sets: the codes. The index of a code is its symbol.
func newTables[C any](list func([]C) []bitio.Code, sets [][]C) []*bitio.VLC {
	tables := make([]*bitio.VLC, len(sets))
	for i, codes := range sets {
		tables[i] = newTable(list(codes))
	}
	return tables
}

// event is a number of zeros and the absolute value of the coefficient after them.
type event struct{ run, level uint8 }

// coefficientSet has the codes for coefficients. The symbol after the last event tells that a different method follows.
type coefficientSet struct {
	codes  []longCode
	events []event
	last   int // The events from this index on are for the last coefficient of a block.
}

// coefficientTable has the tables for the decoder that belong to a [coefficientSet]. The first index of the arrays is 1 for the last
// coefficient of a block.
type coefficientTable struct {
	vlc       *bitio.VLC
	events    []event
	last      int
	mostLevel [2][64]uint8 // The largest level that has a code for each run.
	mostRun   [2][64]uint8 // The largest run that has a code for each level.
	escape    int32
}

// newCoefficients makes the tables for all sets.
func newCoefficients() (tables [len(coefficientSets)]coefficientTable) {
	for i := range coefficientSets {
		set, t := &coefficientSets[i], &tables[i]
		t.vlc = newTable(mpegtables.ListLong(set.codes))
		t.events, t.last, t.escape = set.events, set.last, int32(len(set.events))
		for j, e := range set.events {
			part := 0
			if j >= set.last {
				part = 1
			}
			t.mostLevel[part][e.run] = max(t.mostLevel[part][e.run], e.level)
			t.mostRun[part][e.level] = max(t.mostRun[part][e.level], e.run)
		}
	}
	return tables
}

// These are the indexes of the pairs of tables in coefficientSets, one for intra blocks and one for the others.
const (
	highMotionSet = 0
	lowMotionSet  = 2
	middleRateSet = 4
	highRateSet   = 6
)

// split is the shape of the transforms in a block of 8 by 8 pixels.
type split uint8

// These are the values of [split]. The names tell the number of columns and rows.
const (
	split8x8 split = iota
	split8x4Bottom
	split8x4Top
	split8x4 // Both halves.
	split4x8Right
	split4x8Left
	split4x8 // Both halves.
	split4x4
)

// blockSplits has the shape for each symbol of codeTables.blockSplit.
var blockSplits = [3][8]split{
	{split8x4, split4x8, split8x8, split4x4, split8x4Top, split8x4Bottom, split4x8Right, split4x8Left},
	{split8x8, split4x8Right, split4x8Left, split4x4, split8x4, split4x8, split8x4Bottom, split8x4Top},
	{split8x8, split4x8, split4x4, split8x4Bottom, split4x8Right, split4x8Left, split8x4, split8x4Top},
}

// pictureSplits has the shape for each code in the header of a picture.
var pictureSplits = [4]split{split8x8, split8x4, split4x8, split4x4}

// frameVectors tells how many vectors a macroblock of an interlaced frame has.
type frameVectors uint8

// These are the values of [frameVectors].
const (
	oneVector frameVectors = iota
	twoFieldVectors
	fourVectors
	fourFieldVectors // Two vectors for each field.
	noVectors        // The macroblock is an intra macroblock.
)

// frameMode is the mode of a macroblock in an interlaced frame.
type frameMode struct {
	vectors         frameVectors
	hasFieldBlocks  bool // The transform is separate for the two fields.
	hasDifference   bool // There is a difference to the one predicted vector.
	hasCoefficients bool
}

// frameModes has the mode for each symbol. The first index is 1 if macroblocks can have four vectors.
var frameModes = [2][15]frameMode{
	{
		{oneVector, false, true, true}, {oneVector, true, true, true}, {oneVector, false, true, false},
		{oneVector, false, false, true}, {oneVector, true, false, true},
		{twoFieldVectors, false, false, true}, {twoFieldVectors, true, false, true}, {twoFieldVectors, true, false, false},
		{noVectors, false, false, false},
	}, {
		{oneVector, false, true, true}, {oneVector, true, true, true}, {oneVector, false, true, false},
		{oneVector, false, false, true}, {oneVector, true, false, true},
		{twoFieldVectors, false, false, true}, {twoFieldVectors, true, false, true}, {twoFieldVectors, true, false, false},
		{fourVectors, false, false, true}, {fourVectors, true, false, true}, {fourVectors, false, false, false},
		{fourFieldVectors, false, false, true}, {fourFieldVectors, true, false, true}, {fourFieldVectors, true, false, false},
		{noVectors, false, false, false},
	},
}

// quantizers has the quantizer for each index in the header of a picture. The first index is 0 if the header does not tell the
// type of the quantizer.
var quantizers = [2][32]uint8{
	{0, 1, 2, 3, 4, 5, 6, 7, 8, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20, 21, 22, 23, 24, 25, 27, 29, 31},
	{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20, 21, 22, 23, 24, 25, 26, 27, 28, 29, 30, 31},
}

// meanScales has the quantizer of the first coefficient of intra blocks for each quantizer.
var meanScales = [32]uint8{
	0, 2, 4, 8, 8, 8, 9, 9, 10, 10, 11, 11, 12, 12, 13, 13, 14, 14, 15, 15, 16, 16, 17, 17, 18, 18, 19, 19, 20, 20, 21, 21,
}

// timeFractions has the time of a B-picture between its references, in units of 1/256. The value -1 is not permitted, and 0 tells
// that the picture has only intra macroblocks.
var timeFractions = [23]int16{
	128, 85, 170, 64, 192, 51, 102, 153, 204, 43, 215, 37, 74, 111, 148, 185, 222, 32, 96, 160, 224, -1, 0,
}

// These are the sequences of coefficients. The advanced profile has all of them, and the others have only small.
var (
	smallOrder = [16]uint8{0, 8, 16, 1, 9, 24, 17, 2, 10, 18, 25, 3, 11, 26, 19, 27}
	wideOrder  = [32]uint8{
		0, 8, 1, 16, 2, 9, 10, 3, 24, 17, 4, 11, 18, 12, 5, 19, 25, 13, 20, 26, 27, 6, 21, 28, 14, 22, 29, 7, 30, 15, 23, 31,
	}
	tallOrder = [32]uint8{
		0, 1, 8, 2, 9, 16, 17, 24, 10, 32, 25, 18, 40, 3, 33, 26, 48, 11, 56, 41, 34, 49, 57, 42, 19, 50, 27, 58, 35, 43, 51, 59,
	}
	interlacedOrder = [64]uint8{
		0, 1, 8, 2, 3, 9, 16, 4, 5, 6, 7, 10, 17, 24, 11, 18, 25, 32, 12, 13, 14, 15, 19, 20, 21, 22, 23, 26, 33, 40, 27, 34,
		41, 48, 28, 35, 42, 49, 56, 57, 50, 43, 36, 29, 30, 31, 39, 38, 37, 44, 51, 58, 59, 52, 45, 46, 47, 55, 54, 53, 60, 61, 62, 63,
	}
	interlacedWideOrder = [32]uint8{
		0, 8, 16, 24, 1, 9, 2, 17, 25, 10, 3, 18, 26, 4, 11, 19, 12, 5, 13, 20, 27, 6, 21, 28, 14, 22, 29, 7, 30, 15, 23, 31,
	}
	interlacedTallOrder = [32]uint8{
		0, 1, 2, 8, 16, 9, 24, 17, 10, 3, 32, 40, 48, 56, 25, 18, 33, 26, 41, 34, 49, 57, 11, 42, 19, 50, 27, 58, 35, 43, 51, 59,
	}
	interlacedSmallOrder = [16]uint8{0, 8, 16, 24, 1, 9, 17, 2, 25, 10, 18, 3, 26, 11, 19, 27}
)

// inverses has the factors that replace a division by a number from 1 to 63. The unit is 1/0x40000.
var inverses = [63]int32{
	0x40000, 0x20000, 0x15555, 0x10000, 0xCCCD, 0xAAAB, 0x9249, 0x8000, 0x71C7, 0x6666, 0x5D17, 0x5555, 0x4EC5, 0x4925, 0x4444, 0x4000,
	0x3C3C, 0x38E4, 0x35E5, 0x3333, 0x30C3, 0x2E8C, 0x2C86, 0x2AAB, 0x28F6, 0x2762, 0x25ED, 0x2492, 0x234F, 0x2222, 0x2108, 0x2000,
	0x1F08, 0x1E1E, 0x1D42, 0x1C72, 0x1BAD, 0x1AF3, 0x1A42, 0x199A, 0x18FA, 0x1862, 0x17D0, 0x1746, 0x16C1, 0x1643, 0x15CA, 0x1555,
	0x14E6, 0x147B, 0x1414, 0x13B1, 0x1352, 0x12F7, 0x129E, 0x1249, 0x11F7, 0x11A8, 0x115B, 0x1111, 0x10C9, 0x1084, 0x1041,
}

// fieldScales has the factors that change a vector to one field into a vector to the other field. The index is the distance to the
// reference picture.
type fieldScales struct {
	near    [4]int32 // For the vector with the shorter distance.
	far     [4]int32 // For a small vector with the longer distance.
	farRest [4]int32 // For the part of a larger vector after the limit.
	limitX  [4]int32
	limitY  [4]int32
	offsetX [4]int32
	offsetY [4]int32
}

// forwardScales is for P-pictures and for the vectors to the previous picture. The index is 1 for the second field.
var forwardScales = [2]fieldScales{
	{
		[4]int32{128, 192, 213, 224}, [4]int32{512, 341, 307, 293}, [4]int32{219, 236, 242, 245},
		[4]int32{32, 48, 53, 56}, [4]int32{8, 12, 13, 14}, [4]int32{37, 20, 14, 11}, [4]int32{10, 5, 4, 3},
	}, {
		[4]int32{128, 64, 43, 32}, [4]int32{512, 1024, 1536, 2048}, [4]int32{219, 204, 200, 198},
		[4]int32{32, 16, 11, 8}, [4]int32{8, 4, 3, 2}, [4]int32{37, 52, 56, 58}, [4]int32{10, 13, 14, 15},
	},
}

// backwardScales is for the vectors from the first field of a B-picture to the next picture.
var backwardScales = fieldScales{
	[4]int32{171, 205, 219, 228}, [4]int32{384, 320, 299, 288}, [4]int32{230, 239, 244, 246},
	[4]int32{43, 51, 55, 57}, [4]int32{11, 13, 14, 14}, [4]int32{26, 17, 12, 10}, [4]int32{7, 4, 3, 3},
}
