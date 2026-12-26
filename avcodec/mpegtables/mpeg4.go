// Tables of the encoder for MPEG-4
// Copyright (c) 2000,2001 Fabrice Bellard
// H.263+ support
// Copyright (c) 2001 Juan J. Sierralta P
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

// Ported to Go from libavcodec/mpeg4data.h, libavcodec/h263data.c, and libavcodec/mpegvideodata.c in FFmpeg 9.1.

package mpegtables

// H263CodeCount is the number of the coefficients that have a code in H.263 and MPEG-4.
const H263CodeCount = 102

// HorizontalOrder is the order of the coefficients if the prediction of the block is from the block above.
var HorizontalOrder = [64]uint8{
	0, 1, 2, 3, 8, 9, 16, 17, 10, 11, 4, 5, 6, 7, 15, 14, 13, 12, 19, 18, 24, 25, 32, 33, 26, 27, 20, 21, 22, 23, 28, 29, 30,
	31, 34, 35, 40, 41, 48, 49, 42, 43, 36, 37, 38, 39, 44, 45, 46, 47, 50, 51, 56, 57, 58, 59, 52, 53, 54, 55, 60, 61, 62,
	63,
}

// IntraTypeCodes has the codes for the type of an intra macroblock in an I-picture.
// The index is the pattern of the two chroma blocks, plus 4 if the quantizer changes.
var IntraTypeCodes = [9]Code{
	{1, 1}, {1, 3}, {2, 3}, {3, 3}, {1, 4}, {1, 6}, {2, 6}, {3, 6}, {1, 9},
}

// InterTypeCodes has the codes for the type of a macroblock in a P-picture.
// The index is the pattern of the two chroma blocks, plus the sum of the constants with the prefix type.
var InterTypeCodes = [28]Code{
	{1, 1}, {3, 4}, {2, 4}, {5, 6}, {3, 5}, {4, 8}, {3, 8}, {3, 7}, {3, 3}, {7, 7}, {6, 7}, {5, 9}, {4, 6}, {4, 9}, {3, 9},
	{2, 9}, {2, 3}, {5, 7}, {4, 7}, {5, 8}, {1, 9}, {0, 0}, {0, 0}, {0, 0}, {2, 11}, {12, 13}, {14, 13}, {15, 13},
}

// LumaPatternCodes has the codes for the pattern of the four luma blocks. The index is inverted for macroblocks that are not intra.
var LumaPatternCodes = [16]Code{
	{3, 4}, {5, 5}, {4, 5}, {9, 4}, {3, 5}, {7, 4}, {2, 6}, {11, 4}, {2, 5}, {3, 6}, {5, 4}, {10, 4}, {4, 4}, {8, 4}, {6, 4},
	{3, 2},
}

// LumaMeanCodes has the codes for the sizes of the mean value of a luma block in MPEG-4.
var LumaMeanCodes = [13]Code{
	{3, 3}, {3, 2}, {2, 2}, {2, 3}, {1, 3}, {1, 4}, {1, 5}, {1, 6}, {1, 7}, {1, 8}, {1, 9}, {1, 10}, {1, 11},
}

// ChromaMeanCodes has the codes for the sizes of the mean value of a chroma block in MPEG-4.
var ChromaMeanCodes = [13]Code{
	{3, 2}, {2, 2}, {1, 2}, {1, 3}, {1, 4}, {1, 5}, {1, 6}, {1, 7}, {1, 8}, {1, 9}, {1, 10}, {1, 11}, {1, 12},
}

// IntraRunCodes has the codes for the coefficients of intra blocks in MPEG-4.
var IntraRunCodes = [H263CodeCount]Code{
	{2, 2}, {6, 3}, {15, 4}, {13, 5}, {12, 5}, {21, 6}, {19, 6}, {18, 6}, {23, 7}, {31, 8}, {30, 8}, {29, 8}, {37, 9},
	{36, 9}, {35, 9}, {33, 9}, {33, 10}, {32, 10}, {15, 10}, {14, 10}, {7, 11}, {6, 11}, {32, 11}, {33, 11}, {80, 12},
	{81, 12}, {82, 12}, {14, 4}, {20, 6}, {22, 7}, {28, 8}, {32, 9}, {31, 9}, {13, 10}, {34, 11}, {83, 12}, {85, 12}, {11, 5},
	{21, 7}, {30, 9}, {12, 10}, {86, 12}, {17, 6}, {27, 8}, {29, 9}, {11, 10}, {16, 6}, {34, 9}, {10, 10}, {13, 6}, {28, 9},
	{8, 10}, {18, 7}, {27, 9}, {84, 12}, {20, 7}, {26, 9}, {87, 12}, {25, 8}, {9, 10}, {24, 8}, {35, 11}, {23, 8}, {25, 9},
	{24, 9}, {7, 10}, {88, 12}, {7, 4}, {12, 6}, {22, 8}, {23, 9}, {6, 10}, {5, 11}, {4, 11}, {89, 12}, {15, 6}, {22, 9},
	{5, 10}, {14, 6}, {4, 10}, {17, 7}, {36, 11}, {16, 7}, {37, 11}, {19, 7}, {90, 12}, {21, 8}, {91, 12}, {20, 8}, {19, 8},
	{26, 8}, {21, 9}, {20, 9}, {19, 9}, {18, 9}, {17, 9}, {38, 11}, {39, 11}, {92, 12}, {93, 12}, {94, 12}, {95, 12},
}

// IntraRuns has the number of zeros before the coefficient for each code.
var IntraRuns = [H263CodeCount]uint8{
	0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 2, 2, 2, 2,
	2, 3, 3, 3, 3, 4, 4, 4, 5, 5, 5, 6, 6, 6, 7, 7, 7, 8, 8, 9, 9, 10, 11, 12, 13, 14, 0, 0, 0, 0, 0, 0, 0, 0, 1, 1, 1, 2, 2,
	3, 3, 4, 4, 5, 5, 6, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20,
}

// IntraLevels has the absolute coefficient for each code.
var IntraLevels = [H263CodeCount]uint8{
	1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20, 21, 22, 23, 24, 25, 26, 27, 1, 2, 3, 4, 5, 6, 7, 8,
	9, 10, 1, 2, 3, 4, 5, 1, 2, 3, 4, 1, 2, 3, 1, 2, 3, 1, 2, 3, 1, 2, 3, 1, 2, 1, 2, 1, 1, 1, 1, 1, 1, 2, 3, 4, 5, 6, 7, 8,
	1, 2, 3, 1, 2, 1, 2, 1, 2, 1, 2, 1, 2, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1,
}

// InterRunCodes has the codes for the coefficients of the other blocks.
var InterRunCodes = [H263CodeCount]Code{
	{2, 2}, {15, 4}, {21, 6}, {23, 7}, {31, 8}, {37, 9}, {36, 9}, {33, 10}, {32, 10}, {7, 11}, {6, 11}, {32, 11}, {6, 3},
	{20, 6}, {30, 8}, {15, 10}, {33, 11}, {80, 12}, {14, 4}, {29, 8}, {14, 10}, {81, 12}, {13, 5}, {35, 9}, {13, 10}, {12, 5},
	{34, 9}, {82, 12}, {11, 5}, {12, 10}, {83, 12}, {19, 6}, {11, 10}, {84, 12}, {18, 6}, {10, 10}, {17, 6}, {9, 10}, {16, 6},
	{8, 10}, {22, 7}, {85, 12}, {21, 7}, {20, 7}, {28, 8}, {27, 8}, {33, 9}, {32, 9}, {31, 9}, {30, 9}, {29, 9}, {28, 9},
	{27, 9}, {26, 9}, {34, 11}, {35, 11}, {86, 12}, {87, 12}, {7, 4}, {25, 9}, {5, 11}, {15, 6}, {4, 11}, {14, 6}, {13, 6},
	{12, 6}, {19, 7}, {18, 7}, {17, 7}, {16, 7}, {26, 8}, {25, 8}, {24, 8}, {23, 8}, {22, 8}, {21, 8}, {20, 8}, {19, 8},
	{24, 9}, {23, 9}, {22, 9}, {21, 9}, {20, 9}, {19, 9}, {18, 9}, {17, 9}, {7, 10}, {6, 10}, {5, 10}, {4, 10}, {36, 11},
	{37, 11}, {38, 11}, {39, 11}, {88, 12}, {89, 12}, {90, 12}, {91, 12}, {92, 12}, {93, 12}, {94, 12}, {95, 12},
}

// InterRuns has the number of zeros before the coefficient for each code.
var InterRuns = [H263CodeCount]uint8{
	0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1, 1, 1, 1, 1, 1, 2, 2, 2, 2, 3, 3, 3, 4, 4, 4, 5, 5, 5, 6, 6, 6, 7, 7, 8, 8, 9, 9,
	10, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20, 21, 22, 23, 24, 25, 26, 0, 0, 0, 1, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12,
	13, 14, 15, 16, 17, 18, 19, 20, 21, 22, 23, 24, 25, 26, 27, 28, 29, 30, 31, 32, 33, 34, 35, 36, 37, 38, 39, 40,
}

// InterLevels has the absolute coefficient for each code.
var InterLevels = [H263CodeCount]uint8{
	1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 1, 2, 3, 4, 5, 6, 1, 2, 3, 4, 1, 2, 3, 1, 2, 3, 1, 2, 3, 1, 2, 3, 1, 2, 1, 2, 1, 2,
	1, 2, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 2, 3, 1, 2, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1,
	1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1,
}

// MPEG4IntraMatrix is the usual matrix of MPEG-4 for intra blocks.
var MPEG4IntraMatrix = [64]uint16{
	8, 17, 18, 19, 21, 23, 25, 27, 17, 18, 19, 21, 23, 25, 27, 28, 20, 21, 22, 23, 24, 26, 28, 30, 21, 22, 23, 24, 26, 28, 30,
	32, 22, 23, 24, 26, 28, 30, 32, 35, 23, 24, 26, 28, 30, 32, 35, 38, 25, 26, 28, 30, 32, 35, 38, 41, 27, 28, 30, 32, 35,
	38, 41, 45,
}

// MPEG4InterMatrix is the usual matrix of MPEG-4 for the other blocks.
var MPEG4InterMatrix = [64]uint16{
	16, 17, 18, 19, 20, 21, 22, 23, 17, 18, 19, 20, 21, 22, 23, 24, 18, 19, 20, 21, 22, 23, 24, 25, 19, 20, 21, 22, 23, 24,
	26, 27, 20, 21, 22, 23, 25, 26, 27, 28, 21, 22, 23, 24, 26, 27, 28, 30, 22, 23, 24, 26, 27, 28, 30, 31, 23, 24, 25, 27,
	28, 30, 31, 33,
}

// MPEG4LumaScales has the scale of the mean value of a luma block for each quantizer.
var MPEG4LumaScales = [32]uint8{
	0, 8, 8, 8, 8, 10, 12, 14, 16, 17, 18, 19, 20, 21, 22, 23, 24, 25, 26, 27, 28, 29, 30, 31, 32, 34, 36, 38, 40, 42, 44, 46,
}

// MPEG4ChromaScales has the scale of the mean value of a chroma block for each quantizer.
var MPEG4ChromaScales = [32]uint8{
	0, 8, 8, 8, 8, 9, 9, 10, 10, 11, 11, 12, 12, 13, 13, 14, 14, 15, 15, 16, 16, 17, 17, 18, 18, 19, 20, 21, 22, 23, 24, 25,
}
