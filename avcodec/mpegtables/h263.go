// Tables of the encoders for H.263 and similar formats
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

// Ported to Go from libavcodec/h263data.c, libavcodec/h263dsp.c, and libavcodec/ituh263enc.c in FFmpeg 9.1.

package mpegtables

// AdvancedRunCodes has the codes for the coefficients of intra blocks in the advanced intra mode of H.263+.
var AdvancedRunCodes = [H263CodeCount]Code{
	{2, 2}, {6, 3}, {14, 4}, {12, 5}, {13, 5}, {16, 6}, {17, 6}, {18, 6}, {22, 7}, {27, 8}, {32, 9}, {33, 9}, {26, 9},
	{27, 9}, {28, 9}, {29, 9}, {30, 9}, {31, 9}, {35, 11}, {34, 11}, {87, 12}, {86, 12}, {85, 12}, {84, 12}, {83, 12},
	{15, 4}, {20, 6}, {20, 7}, {30, 8}, {15, 10}, {33, 11}, {80, 12}, {11, 5}, {21, 7}, {14, 10}, {9, 10}, {21, 6}, {29, 8},
	{13, 10}, {81, 12}, {19, 6}, {35, 9}, {7, 11}, {23, 7}, {34, 9}, {82, 12}, {28, 8}, {12, 10}, {31, 8}, {11, 10},
	{37, 9}, {10, 10}, {36, 9}, {6, 11}, {33, 10}, {32, 10}, {8, 10}, {32, 11}, {7, 4}, {12, 6}, {16, 7}, {19, 8}, {17, 9},
	{18, 9}, {4, 10}, {39, 11}, {38, 11}, {95, 12}, {15, 6}, {19, 9}, {5, 10}, {37, 11}, {14, 6}, {20, 9}, {36, 11},
	{13, 6}, {6, 10}, {94, 12}, {17, 7}, {7, 10}, {19, 7}, {93, 12}, {18, 7}, {92, 12}, {20, 8}, {91, 12}, {21, 8}, {26, 8},
	{25, 8}, {24, 8}, {23, 8}, {22, 8}, {25, 9}, {21, 9}, {22, 9}, {24, 9}, {23, 9}, {4, 11}, {5, 11}, {88, 12}, {89, 12},
	{90, 12},
}

// AdvancedRuns has the number of zeros before the coefficient for each code.
var AdvancedRuns = [H263CodeCount]uint8{
	0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1, 1, 1, 1, 1, 1, 1, 2, 2, 2, 2, 3, 3, 3, 3,
	4, 4, 4, 5, 5, 5, 6, 6, 7, 7, 8, 8, 9, 9, 10, 11, 12, 13, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1, 1, 1, 1, 2, 2, 2, 3, 3, 3, 4,
	4, 5, 5, 6, 6, 7, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20, 21, 22, 23,
}

// AdvancedLevels has the absolute coefficient for each code.
var AdvancedLevels = [H263CodeCount]uint8{
	1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20, 21, 22, 23, 24, 25, 1, 2, 3, 4, 5, 6, 7, 1, 2, 3,
	4, 1, 2, 3, 4, 1, 2, 3, 1, 2, 3, 1, 2, 1, 2, 1, 2, 1, 2, 1, 1, 1, 1, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 1, 2, 3, 4, 1, 2, 3,
	1, 2, 3, 1, 2, 1, 2, 1, 2, 1, 2, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1,
}

// WrongRuns has the number of positions that a decoder moves if it reads each code of advancedRunCodes with the wrong table.
var WrongRuns = [H263CodeCount]uint8{
	1, 2, 3, 5, 4, 10, 9, 8, 11, 15, 17, 16, 23, 22, 21, 20, 19, 18, 25, 24, 27, 26, 11, 7, 6, 1, 2, 13, 2, 2, 2, 2, 6, 12,
	3, 9, 1, 3, 4, 3, 7, 4, 1, 1, 5, 5, 14, 6, 1, 7, 1, 8, 1, 1, 1, 1, 10, 1, 1, 5, 9, 17, 25, 24, 29, 33, 32, 41, 2, 23,
	28, 31, 3, 22, 30, 4, 27, 40, 8, 26, 6, 39, 7, 38, 16, 37, 15, 10, 11, 12, 13, 14, 1, 21, 20, 18, 19, 2, 1, 34, 35, 36,
}

// DoubledScales has the scale of the mean value for each quantizer in the advanced intra mode.
var DoubledScales = func() (scales [32]uint8) {
	for q := range scales {
		scales[q] = uint8(2 * q)
	}
	return scales
}()

// ModifiedChromaScales has the quantizer of the chroma for each quantizer of the luma, if H.263+ changes the quantizer.
var ModifiedChromaScales = [32]uint8{
	0, 1, 2, 3, 4, 5, 6, 6, 7, 8, 9, 9, 10, 10, 11, 11, 12, 12, 12, 13, 13, 13, 14, 14, 14, 14, 14, 15, 15, 15, 15, 15,
}

// EdgeStrengths has the strength of the filter for the edges of the blocks for each quantizer.
var EdgeStrengths = [32]uint8{
	0, 1, 1, 2, 2, 3, 3, 4, 4, 4, 5, 5, 6, 6, 7, 7, 7, 8, 8, 8, 9, 9, 9, 10, 10, 10, 11, 11, 11, 12, 12, 12,
}
