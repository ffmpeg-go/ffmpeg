// Tables for the AC-3 and E-AC-3 encoders
// Copyright (c) 2000 Fabrice Bellard
// Copyright (c) 2006-2010 Justin Ruggles <justin.ruggles@gmail.com>
// Copyright (c) 2006-2010 Prakash Punnoor <prakash@punnoor.de>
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

// Ported to Go from libavcodec/ac3enc.c and libavcodec/ac3dsp.c in FFmpeg 9.1.

package ac3

// bandwidthCodes contains the usual bandwidth code. The indexes are the number of channels with the full bandwidth less 1,
// the code of the sample rate, and the code of the bit rate.
var bandwidthCodes = [5][3][len(bitRates)]uint8{
	{
		{0, 0, 0, 12, 16, 32, 48, 48, 48, 48, 48, 48, 48, 48, 48, 48, 48, 48, 48},
		{0, 0, 0, 16, 20, 36, 56, 56, 56, 56, 56, 56, 56, 56, 56, 56, 56, 56, 56},
		{0, 0, 0, 32, 40, 60, 60, 60, 60, 60, 60, 60, 60, 60, 60, 60, 60, 60, 60},
	},
	{
		{0, 0, 0, 0, 0, 0, 0, 20, 24, 32, 48, 48, 48, 48, 48, 48, 48, 48, 48},
		{0, 0, 0, 0, 0, 0, 4, 24, 28, 36, 56, 56, 56, 56, 56, 56, 56, 56, 56},
		{0, 0, 0, 0, 0, 0, 20, 44, 52, 60, 60, 60, 60, 60, 60, 60, 60, 60, 60},
	},
	{
		{0, 0, 0, 0, 0, 0, 0, 0, 0, 16, 24, 32, 40, 48, 48, 48, 48, 48, 48},
		{0, 0, 0, 0, 0, 0, 0, 0, 4, 20, 28, 36, 44, 56, 56, 56, 56, 56, 56},
		{0, 0, 0, 0, 0, 0, 0, 0, 20, 40, 48, 60, 60, 60, 60, 60, 60, 60, 60},
	},
	{
		{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 12, 24, 32, 48, 48, 48, 48, 48, 48},
		{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 16, 28, 36, 56, 56, 56, 56, 56, 56},
		{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 32, 48, 60, 60, 60, 60, 60, 60, 60},
	},
	{
		{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 8, 20, 32, 40, 48, 48, 48, 48},
		{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 12, 24, 36, 44, 56, 56, 56, 56},
		{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 28, 44, 60, 60, 60, 60, 60, 60},
	},
}

// couplingStarts contains the usual first band of the coupling channel, or -1 if coupling does not help. The indexes are the
// [Mode] less ModeStereo, the code of the sample rate, and the code of the bit rate.
var couplingStarts = [6][3][len(bitRates)]int8{
	{
		{0, 0, 0, 0, 0, 0, 0, 1, 1, 7, 8, 11, 12, -1, -1, -1, -1, -1, -1},
		{0, 0, 0, 0, 0, 0, 1, 3, 5, 7, 10, 12, 13, -1, -1, -1, -1, -1, -1},
		{0, 0, 0, 0, 1, 2, 2, 9, 13, 15, -1, -1, -1, -1, -1, -1, -1, -1, -1},
	},
	{
		{0, 0, 0, 0, 0, 0, 0, 0, 2, 2, 6, 9, 11, 12, 13, -1, -1, -1, -1},
		{0, 0, 0, 0, 0, 0, 0, 0, 2, 2, 6, 9, 11, 12, 13, -1, -1, -1, -1},
		{-1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1},
	},
	{
		{0, 0, 0, 0, 0, 0, 0, 0, 2, 2, 6, 9, 11, 12, 13, -1, -1, -1, -1},
		{0, 0, 0, 0, 0, 0, 0, 0, 2, 2, 6, 9, 11, 12, 13, -1, -1, -1, -1},
		{-1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1},
	},
	{
		{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 3, 2, 10, 11, 11, 12, 12, 14, -1},
		{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 3, 2, 10, 11, 11, 12, 12, 14, -1},
		{-1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1},
	},
	{
		{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 3, 2, 10, 11, 11, 12, 12, 14, -1},
		{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 3, 2, 10, 11, 11, 12, 12, 14, -1},
		{-1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1},
	},
	{
		{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1, 6, 8, 11, 12, 12, -1, -1},
		{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1, 6, 8, 11, 12, 12, -1, -1},
		{-1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1},
	},
}

// quantizer describes how to store the mantissas for one bit allocation pointer.
type quantizer struct {
	levels int32 // The number of levels, or zero if the mantissas use all numbers with the given number of bits.
	bits   uint8 // The number of bits for a mantissa or for a group of them.
	size   uint8 // The number of mantissas in a group.
	factor uint8 // The factor for the first mantissa of a group.
}

// quantizers contains the quantizer for each pointer.
var quantizers = [16]quantizer{
	{size: 1}, {3, 5, 3, 9}, {5, 7, 3, 25}, {7, 3, 1, 1}, {11, 7, 2, 11}, {15, 4, 1, 1},
	{bits: 5, size: 1}, {bits: 6, size: 1}, {bits: 7, size: 1}, {bits: 8, size: 1}, {bits: 9, size: 1}, {bits: 10, size: 1},
	{bits: 11, size: 1}, {bits: 12, size: 1}, {bits: 14, size: 1}, {bits: 16, size: 1},
}

// strategyForUses contains the strategy for exponents that several blocks use. The indexes are the code of the number of
// blocks in the frame, and the number of blocks that use the exponents again.
var strategyForUses = [4][maxBlocks]uint8{
	{fine, fine, fine, fine, fine, fine},
	{fine, fine, fine, fine, fine, fine},
	{middle, middle, fine, fine, fine, fine},
	{coarse, middle, middle, fine, fine, fine},
}

// These tables contain the levels to which AC-3 refers with a code of two bits.
var (
	centerChoices   = []float32{gainLevels[4], gainLevels[5], gainLevels[6]}
	surroundChoices = []float32{gainLevels[4], gainLevels[6], gainLevels[7]}
)
