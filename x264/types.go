// The types of the x264 encoder
// Copyright (C) 2003-2025 x264 project
//
// This file is part of ffmpeg-go.
//
// ffmpeg-go is free software; you can redistribute it and/or modify
// it under the terms of the GNU General Public License as published by
// the Free Software Foundation; either version 2 of the License, or
// (at your option) any later version.
//
// ffmpeg-go is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU General Public License for more details.

// Ported to Go from common/macroblock.h and common/tables.c in x264 core 165, commit b35605ac.

package x264

// These are the limits of the encoder.
const (
	maxBFrames          = 16
	maxReferences       = 16
	maxThreads          = 128
	maxLookaheadThreads = 16
	maxLookahead        = 250
	threadHeight        = 24 // The number of rows that a thread can use below the row that it encodes.
	sourceStride        = 16 // The distance between two rows in the copy of the source macroblock.
	outputStride        = 32 // The distance between two rows in the copy of the decoded macroblock.
	padRows             = 32 // The number of rows above and below a picture.
	padColumns          = 32 // The number of columns at each side of a picture.
	maxSpecQuantizer    = 51 // The largest quantizer of the standard for 8 bits.
	extraQuantizers     = 18 // The number of quantizers above the standard. The rate control uses them in an emergency.
)

// sample is the type of a sample: uint8 for 8 bits, and uint16 for 10 bits.
type sample interface{ ~uint8 | ~uint16 }

// depthOf returns the number of bits in a sample.
func depthOf[P sample]() int {
	if ^P(0) == 255 {
		return 8
	}
	return 10
}

// mostOf returns the largest value of a sample.
func mostOf[P sample]() int { return 1<<depthOf[P]() - 1 }

// quantizerOffset returns the difference between the internal quantizers and the quantizers of the standard.
func quantizerOffset[P sample]() int { return 6 * (depthOf[P]() - 8) }

// maxQuantizerSpec returns the largest internal quantizer of the standard.
func maxQuantizerSpec[P sample]() int { return maxSpecQuantizer + quantizerOffset[P]() }

// maxQuantizer returns the largest internal quantizer.
func maxQuantizer[P sample]() int { return maxQuantizerSpec[P]() + extraQuantizers }

// These arrays have a size for the largest number of bits.
const (
	quantizers     = maxSpecQuantizer + 6*2 + extraQuantizers + 1
	specQuantizers = maxSpecQuantizer + 6*2 + 1
)

// vector is a motion vector. The units are quarters of a pixel.
type vector [2]int16

// sliceType is the type of a slice. The values are the values in the stream.
type sliceType int

// These are the values of [sliceType].
const (
	sliceP sliceType = 0
	sliceB sliceType = 1
	sliceI sliceType = 2
)

// chromaFormat is the format of the chroma. The values are the values in the stream.
type chromaFormat int

// These are the values of [chromaFormat].
const (
	chroma400 chromaFormat = 0
	chroma420 chromaFormat = 1
	chroma422 chromaFormat = 2
	chroma444 chromaFormat = 3
)

// blockSize is the size of a block of samples.
type blockSize int

// These are the values of [blockSize].
const (
	size16x16 blockSize = iota
	size16x8
	size8x16
	size8x8
	size8x4
	size4x8
	size4x4
	size4x16
	size4x2
	size2x8
	size2x4
	size2x2
	blockSizes
)

// blockWidths and blockHeights have the number of columns and rows of each size.
var (
	blockWidths  = [blockSizes]int{16, 16, 8, 8, 8, 4, 4, 4, 4, 2, 2, 2}
	blockHeights = [blockSizes]int{16, 8, 16, 8, 4, 8, 4, 16, 2, 8, 4, 2}
)

// sizeOf has the size of a block. The indexes are the height and the width in units of four pixels.
var sizeOf = [5][5]blockSize{
	1: {1: size4x4, 2: size8x4},
	2: {1: size4x8, 2: size8x8, 4: size16x8},
	4: {1: size4x16, 2: size8x16, 4: size16x16},
}

// macroblockType is the type of a macroblock.
type macroblockType int8

// These are the values of [macroblockType]. In the names of the types for B slices, the two parts are the lists of the first
// and the second partition.
const (
	typeI4x4 macroblockType = iota
	typeI8x8
	typeI16x16
	typeIPCM
	typePL0
	typeP8x8
	typePSkip
	typeBDirect
	typeBL0L0
	typeBL0L1
	typeBL0Bi
	typeBL1L0
	typeBL1L1
	typeBL1Bi
	typeBBiL0
	typeBBiL1
	typeBBiBi
	typeB8x8
	typeBSkip
	macroblockTypes
)

// intra tells if the macroblock uses no other picture.
func (t macroblockType) intra() bool { return t >= typeI4x4 && t <= typeIPCM }

// skip tells if the stream has no data for the macroblock.
func (t macroblockType) skip() bool { return t == typePSkip || t == typeBSkip }

// usesList tells which lists the two partitions of a macroblock in a B slice use. The indexes are the type, the list and the
// partition.
var usesList = [macroblockTypes][2][2]bool{
	typePL0:   {{true, true}, {}},
	typePSkip: {{true, true}, {}},
	typeBL0L0: {{true, true}, {}}, typeBL0L1: {{true, false}, {false, true}}, typeBL0Bi: {{true, true}, {false, true}},
	typeBL1L0: {{false, true}, {true, false}}, typeBL1L1: {{}, {true, true}}, typeBL1Bi: {{false, true}, {true, true}},
	typeBBiL0: {{true, true}, {true, false}}, typeBBiL1: {{true, false}, {true, true}}, typeBBiBi: {{true, true}, {true, true}},
}

// partition is the division of a macroblock or of a block of 8x8 pixels.
type partition uint8

// These are the values of [partition]. The first values are for blocks of 8x8 pixels.
const (
	partL04x4 partition = iota
	partL08x4
	partL04x8
	partL08x8
	partL14x4
	partL18x4
	partL14x8
	partL18x8
	partBi4x4
	partBi8x4
	partBi4x8
	partBi8x8
	partDirect8x8
	part8x8
	part16x8
	part8x16
	part16x16
	partitions
)

// partitionUsesList tells if a block of 8x8 pixels uses a list. The first index is the list.
var partitionUsesList = [2][partitions]bool{
	{true, true, true, true, false, false, false, false, true, true, true, true},
	{false, false, false, false, true, true, true, true, true, true, true, true},
}

// partitionSizes has the size of the parts of each partition.
var partitionSizes = [partitions]blockSize{
	size4x4, size8x4, size4x8, size8x8,
	size4x4, size8x4, size4x8, size8x8,
	size4x4, size8x4, size4x8, size8x8,
	size8x8, size8x8, size16x8, size8x16, size16x16,
}

// These are the bits for the macroblocks and blocks that are available.
const (
	hasLeft uint = 1 << iota
	hasTop
	hasTopRight
	hasTopLeft
	hasPrivate
	hasAll = hasLeft | hasTop | hasTopRight | hasTopLeft
)

// These are the modes for the prediction of a 16x16 block.
const (
	predict16V = iota
	predict16H
	predict16DC
	predict16Plane
	predict16DCLeft
	predict16DCTop
	predict16DC128
)

// These are the modes for the prediction of chroma blocks.
const (
	predictChromaDC = iota
	predictChromaH
	predictChromaV
	predictChromaPlane
	predictChromaDCLeft
	predictChromaDCTop
	predictChromaDC128
)

// These are the modes for the prediction of 4x4 and 8x8 blocks.
const (
	predictV = iota
	predictH
	predictDC
	predictDDL
	predictDDR
	predictVR
	predictHD
	predictVL
	predictHU
	predictDCLeft
	predictDCTop
	predictDC128
)

// codedMode16 has the mode in the stream for each mode of a 16x16 block. codedChromaMode is the same for chroma blocks.
var (
	codedMode16     = [7]uint8{predict16V, predict16H, predict16DC, predict16Plane, predict16DC, predict16DC, predict16DC}
	codedChromaMode = [7]uint8{predictChromaDC, predictChromaH, predictChromaV, predictChromaPlane}
)

// codedMode returns the mode in the stream for a mode of a 4x4 or 8x8 block.
//
// Parameters:
//   - mode: the mode, or -1 if it is not available.
func codedMode(mode int8) int8 {
	if mode > predictHU {
		return predictDC
	}
	return mode
}

// neighborsFor has the blocks that each mode of a 4x4 block uses.
var neighborsFor = [12]uint{
	hasTop, hasLeft, hasLeft | hasTop, hasTop | hasTopRight,
	hasLeft | hasTopLeft | hasTop, hasLeft | hasTopLeft | hasTop, hasLeft | hasTopLeft | hasTop,
	hasTop | hasTopRight, hasLeft, hasLeft, hasTop, 0,
}

// These are the categories of coefficients. The categories of the blue and red chroma are only for the format 4:4:4.
const (
	catLumaDC = iota
	catLumaAC
	catLuma4x4
	catChromaDC
	catChromaAC
	catLuma8x8
	catBlueDC
	catBlueAC
	catBlue4x4
	catBlue8x8
	catRedDC
	catRedAC
	catRed4x4
	catRed8x8
	categories
)

// planeCategory has the category for each plane. The first index is the category of the luma.
var planeCategory = [6][3]int{
	catLumaDC:  {catLumaDC, catBlueDC, catRedDC},
	catLumaAC:  {catLumaAC, catBlueAC, catRedAC},
	catLuma4x4: {catLuma4x4, catBlue4x4, catRed4x4},
	catLuma8x8: {catLuma8x8, catBlue8x8, catRed8x8},
}

// The cache has the data of the macroblock and its neighbors in rows of eight entries. The first macroblock entry is at
// cacheStart. The counts of the coefficients have three groups of rows: for the luma and the two chroma planes.
const (
	cacheLuma  = 5 * 8
	cacheSize  = cacheLuma * 3
	cacheStart = 4 + 1*8
	lumaDC     = 48 // The index of the block with the mean values of the luma.
	chromaDC   = 49 // The index of the first block with the mean values of the chroma.
)

// cacheIndex has the position of each block in the cache.
var cacheIndex = [16*3 + 3]uint8{
	12, 13, 20, 21, 14, 15, 22, 23, 28, 29, 36, 37, 30, 31, 38, 39,
	52, 53, 60, 61, 54, 55, 62, 63, 68, 69, 76, 77, 70, 71, 78, 79,
	92, 93, 100, 101, 94, 95, 102, 103, 108, 109, 116, 117, 110, 111, 118, 119,
	0, 40, 80,
}

// blockX and blockY have the position of each 4x4 block, in units of four pixels.
var (
	blockX = [16]int{0, 1, 0, 1, 2, 3, 2, 3, 0, 1, 0, 1, 2, 3, 2, 3}
	blockY = [16]int{0, 0, 1, 1, 0, 0, 1, 1, 2, 2, 3, 3, 2, 2, 3, 3}
)

// blockByRow has the index of the block for each position. The positions are in order of the rows.
var blockByRow = [16]uint8{0, 1, 4, 5, 2, 3, 6, 7, 8, 9, 12, 13, 10, 11, 14, 15}

// blockByColumn is the same with positions in order of the columns.
var blockByColumn = [16]uint8{0, 4, 1, 5, 8, 12, 9, 13, 2, 6, 3, 7, 10, 14, 11, 15}

// blockIndex has the index of the block. The indexes are the column and the row.
var blockIndex = [4][4]uint8{{0, 2, 8, 10}, {1, 3, 9, 11}, {4, 6, 12, 14}, {5, 7, 13, 15}}

// sourceOffset and outputOffset have the first sample of each 4x4 block in the copies of the macroblock.
var sourceOffset, outputOffset = func() (source, output [16]int) {
	for i := range source {
		source[i] = 4*blockX[i] + 4*blockY[i]*sourceStride
		output[i] = 4*blockX[i] + 4*blockY[i]*outputStride
	}
	return source, output
}()

// scan4 and scan8 have the position of each coefficient. The first index is 1 for fields. The blocks have the columns of the
// standard as rows.
var (
	scan4 = [2][16]uint8{
		{0, 4, 1, 2, 5, 8, 12, 9, 6, 3, 7, 10, 13, 14, 11, 15},
		{0, 1, 4, 2, 3, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15},
	}
	scan8 = [2][64]uint8{
		{
			0, 8, 1, 2, 9, 16, 24, 17, 10, 3, 4, 11, 18, 25, 32, 40,
			33, 26, 19, 12, 5, 6, 13, 20, 27, 34, 41, 48, 56, 49, 42, 35,
			28, 21, 14, 7, 15, 22, 29, 36, 43, 50, 57, 58, 51, 44, 37, 30,
			23, 31, 38, 45, 52, 59, 60, 53, 46, 39, 47, 54, 61, 62, 55, 63,
		},
		{
			0, 1, 2, 8, 9, 3, 4, 10, 16, 11, 5, 6, 7, 12, 17, 24,
			18, 13, 14, 15, 19, 25, 32, 26, 20, 21, 22, 23, 27, 33, 40, 34,
			28, 29, 30, 31, 35, 41, 48, 42, 36, 37, 38, 39, 43, 49, 50, 44,
			45, 46, 47, 51, 56, 57, 52, 53, 54, 55, 58, 59, 60, 61, 62, 63,
		},
	}
)

// chromaQuantizers has the quantizer of the chroma for each quantizer of the luma, without offsets.
var chromaQuantizers = [maxSpecQuantizer + 1]uint8{
	0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20, 21, 22, 23, 24, 25, 26, 27, 28, 29,
	29, 30, 31, 32, 32, 33, 34, 34, 35, 35, 36, 36, 37, 37, 37, 38, 38, 38, 39, 39, 39, 39,
}

// transformAllowed tells if a macroblock type permits the 8x8 transform.
var transformAllowed = [macroblockTypes]bool{
	typePL0: true, typeP8x8: true, typeBDirect: true, typeBL0L0: true, typeBL0L1: true, typeBL0Bi: true, typeBL1L0: true,
	typeBL1L1: true, typeBL1Bi: true, typeBBiL0: true, typeBBiL1: true, typeBBiBi: true, typeB8x8: true,
}

// weight has the parameters for a weighted prediction.
type weight struct {
	active bool  // The prediction uses the weight.
	scale  int32 // The factor.
	denom  int32 // The number of bits for the fraction of the factor.
	offset int32 // The value to add.
}

// set changes the weight.
//
// Parameters:
//   - scale, denom, offset: refer to [weight].
func (w *weight) set(scale, denom, offset int32) {
	*w = weight{active: w.active, scale: scale, denom: denom, offset: offset}
}

// noWeight is the weight for a prediction without weights.
var noWeight weight
