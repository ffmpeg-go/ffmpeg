// patterns that hide the errors of rounding
// Copyright (C) 2001-2012 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libswscale/output.c and libswscale/swscale.c in FFmpeg 9.1.

package swscale

// pattern is a set of rows that repeats in the two directions.
type pattern [][8]uint8

// row returns the row of the pattern for a row of the picture. The number of rows is a power of two.
func (p pattern) row(y int) *[8]uint8 { return &p[y&(len(p)-1)] }

// The numbers in the names are the size of the pattern and the number of levels between two colors.

var dither2x2x4 = pattern{
	{1, 3, 1, 3, 1, 3, 1, 3},
	{2, 0, 2, 0, 2, 0, 2, 0},
}

var dither2x2x8 = pattern{
	{6, 2, 6, 2, 6, 2, 6, 2},
	{0, 4, 0, 4, 0, 4, 0, 4},
}

var dither4x4x16 = pattern{
	{8, 4, 11, 7, 8, 4, 11, 7},
	{2, 14, 1, 13, 2, 14, 1, 13},
	{10, 6, 9, 5, 10, 6, 9, 5},
	{0, 12, 3, 15, 0, 12, 3, 15},
}

var dither8x8x32 = pattern{
	{17, 9, 23, 15, 16, 8, 22, 14},
	{5, 29, 3, 27, 4, 28, 2, 26},
	{21, 13, 19, 11, 20, 12, 18, 10},
	{0, 24, 6, 30, 1, 25, 7, 31},
	{16, 8, 22, 14, 17, 9, 23, 15},
	{4, 28, 2, 26, 5, 29, 3, 27},
	{20, 12, 18, 10, 21, 13, 19, 11},
	{1, 25, 7, 31, 0, 24, 6, 30},
}

var dither8x8x73 = pattern{
	{0, 55, 14, 68, 3, 58, 17, 72},
	{37, 18, 50, 32, 40, 22, 54, 35},
	{9, 64, 5, 59, 13, 67, 8, 63},
	{46, 27, 41, 23, 49, 31, 44, 26},
	{2, 57, 16, 71, 1, 56, 15, 70},
	{39, 21, 52, 34, 38, 19, 51, 33},
	{11, 66, 7, 62, 10, 65, 6, 60},
	{48, 30, 43, 25, 47, 29, 42, 24},
}

// OrderedDither returns a number from 0 to 72 of a pattern with 8x8 pixels. The pattern hides the steps between colors.
//
// Parameters:
//   - x, y: the position of the pixel.
func OrderedDither(x, y int) uint8 { return dither8x8x73.row(y)[x&7] }

var dither8x8x220 = pattern{
	{117, 62, 158, 103, 113, 58, 155, 100},
	{34, 199, 21, 186, 31, 196, 17, 182},
	{144, 89, 131, 76, 141, 86, 127, 72},
	{0, 165, 41, 206, 10, 175, 52, 217},
	{110, 55, 151, 96, 120, 65, 162, 107},
	{28, 193, 14, 179, 38, 203, 24, 189},
	{138, 83, 124, 69, 148, 93, 134, 79},
	{7, 172, 48, 213, 3, 168, 45, 210},
}

var dither8x8x128 = pattern{
	{36, 68, 60, 92, 34, 66, 58, 90},
	{100, 4, 124, 28, 98, 2, 122, 26},
	{52, 84, 44, 76, 50, 82, 42, 74},
	{116, 20, 108, 12, 114, 18, 106, 10},
	{32, 64, 56, 88, 38, 70, 62, 94},
	{96, 0, 120, 24, 102, 6, 126, 30},
	{48, 80, 40, 72, 54, 86, 46, 78},
	{112, 16, 104, 8, 118, 22, 110, 14},
}

// reductionPatterns has a pattern for each number of bits that a conversion removes, from 1 to 8.
var reductionPatterns = [8]pattern{
	{
		{0, 1, 0, 1, 0, 1, 0, 1},
		{1, 0, 1, 0, 1, 0, 1, 0},
		{0, 1, 0, 1, 0, 1, 0, 1},
		{1, 0, 1, 0, 1, 0, 1, 0},
		{0, 1, 0, 1, 0, 1, 0, 1},
		{1, 0, 1, 0, 1, 0, 1, 0},
		{0, 1, 0, 1, 0, 1, 0, 1},
		{1, 0, 1, 0, 1, 0, 1, 0},
	},
	{
		{1, 2, 1, 2, 1, 2, 1, 2},
		{3, 0, 3, 0, 3, 0, 3, 0},
		{1, 2, 1, 2, 1, 2, 1, 2},
		{3, 0, 3, 0, 3, 0, 3, 0},
		{1, 2, 1, 2, 1, 2, 1, 2},
		{3, 0, 3, 0, 3, 0, 3, 0},
		{1, 2, 1, 2, 1, 2, 1, 2},
		{3, 0, 3, 0, 3, 0, 3, 0},
	},
	{
		{2, 4, 3, 5, 2, 4, 3, 5},
		{6, 0, 7, 1, 6, 0, 7, 1},
		{3, 5, 2, 4, 3, 5, 2, 4},
		{7, 1, 6, 0, 7, 1, 6, 0},
		{2, 4, 3, 5, 2, 4, 3, 5},
		{6, 0, 7, 1, 6, 0, 7, 1},
		{3, 5, 2, 4, 3, 5, 2, 4},
		{7, 1, 6, 0, 7, 1, 6, 0},
	},
	{
		{4, 8, 7, 11, 4, 8, 7, 11},
		{12, 0, 15, 3, 12, 0, 15, 3},
		{6, 10, 5, 9, 6, 10, 5, 9},
		{14, 2, 13, 1, 14, 2, 13, 1},
		{4, 8, 7, 11, 4, 8, 7, 11},
		{12, 0, 15, 3, 12, 0, 15, 3},
		{6, 10, 5, 9, 6, 10, 5, 9},
		{14, 2, 13, 1, 14, 2, 13, 1},
	},
	{
		{9, 17, 15, 23, 8, 16, 14, 22},
		{25, 1, 31, 7, 24, 0, 30, 6},
		{13, 21, 11, 19, 12, 20, 10, 18},
		{29, 5, 27, 3, 28, 4, 26, 2},
		{8, 16, 14, 22, 9, 17, 15, 23},
		{24, 0, 30, 6, 25, 1, 31, 7},
		{12, 20, 10, 18, 13, 21, 11, 19},
		{28, 4, 26, 2, 29, 5, 27, 3},
	},
	{
		{18, 34, 30, 46, 17, 33, 29, 45},
		{50, 2, 62, 14, 49, 1, 61, 13},
		{26, 42, 22, 38, 25, 41, 21, 37},
		{58, 10, 54, 6, 57, 9, 53, 5},
		{16, 32, 28, 44, 19, 35, 31, 47},
		{48, 0, 60, 12, 51, 3, 63, 15},
		{24, 40, 20, 36, 27, 43, 23, 39},
		{56, 8, 52, 4, 59, 11, 55, 7},
	},
	{
		{18, 34, 30, 46, 17, 33, 29, 45},
		{50, 2, 62, 14, 49, 1, 61, 13},
		{26, 42, 22, 38, 25, 41, 21, 37},
		{58, 10, 54, 6, 57, 9, 53, 5},
		{16, 32, 28, 44, 19, 35, 31, 47},
		{48, 0, 60, 12, 51, 3, 63, 15},
		{24, 40, 20, 36, 27, 43, 23, 39},
		{56, 8, 52, 4, 59, 11, 55, 7},
	},
	{
		{36, 68, 60, 92, 34, 66, 58, 90},
		{100, 4, 124, 28, 98, 2, 122, 26},
		{52, 84, 44, 76, 50, 82, 42, 74},
		{116, 20, 108, 12, 114, 18, 106, 10},
		{32, 64, 56, 88, 38, 70, 62, 94},
		{96, 0, 120, 24, 102, 6, 126, 30},
		{48, 80, 40, 72, 54, 86, 46, 78},
		{112, 16, 104, 8, 118, 22, 110, 14},
	},
}
