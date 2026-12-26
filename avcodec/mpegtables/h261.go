// Tables for the H.261 encoder
// Copyright (c) 2002-2004 Michael Niedermayer <michaelni@gmx.at>
// Copyright (c) 2004 Maarten Daniels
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

// Ported to Go from libavcodec/h261data.c in FFmpeg 9.1.

package mpegtables

// PositionCodes has the codes for the distance to the last macroblock with data. The index is the number of macroblocks between them.
var PositionCodes = [33]Code{
	{1, 1}, {3, 3}, {2, 3}, {3, 4}, {2, 4}, {3, 5}, {2, 5}, {7, 7}, {6, 7}, {11, 8},
	{10, 8}, {9, 8}, {8, 8}, {7, 8}, {6, 8}, {23, 10}, {22, 10}, {21, 10}, {20, 10}, {19, 10},
	{18, 10}, {35, 11}, {34, 11}, {33, 11}, {32, 11}, {31, 11}, {30, 11}, {29, 11}, {28, 11}, {27, 11},
	{26, 11}, {25, 11}, {24, 11},
}

// TypeLengths261 has the lengths of the codes for the types. All codes have the value 1.
var TypeLengths261 = [10]int{4, 7, 1, 5, 9, 8, 10, 3, 2, 6}

// VectorCodes261 has the codes for the absolute differences of vectors.
var VectorCodes261 = [17]Code{
	{1, 1}, {1, 2}, {1, 3}, {1, 4}, {3, 6}, {5, 7}, {4, 7}, {3, 7}, {11, 9}, {10, 9},
	{9, 9}, {17, 10}, {16, 10}, {15, 10}, {14, 10}, {13, 10}, {12, 10},
}

// PatternCodes261 has the codes for the pattern of the blocks with coefficients. The index is the pattern minus 1.
var PatternCodes261 = [63]Code{
	{11, 5}, {9, 5}, {13, 6}, {13, 4}, {23, 7}, {19, 7}, {31, 8}, {12, 4}, {22, 7}, {18, 7},
	{30, 8}, {19, 5}, {27, 8}, {23, 8}, {19, 8}, {11, 4}, {21, 7}, {17, 7}, {29, 8}, {17, 5},
	{25, 8}, {21, 8}, {17, 8}, {15, 6}, {15, 8}, {13, 8}, {3, 9}, {15, 5}, {11, 8}, {7, 8},
	{7, 9}, {10, 4}, {20, 7}, {16, 7}, {28, 8}, {14, 6}, {14, 8}, {12, 8}, {2, 9}, {16, 5},
	{24, 8}, {20, 8}, {16, 8}, {14, 5}, {10, 8}, {6, 8}, {6, 9}, {18, 5}, {26, 8}, {22, 8},
	{18, 8}, {13, 5}, {9, 8}, {5, 8}, {5, 9}, {12, 5}, {8, 8}, {4, 8}, {4, 9}, {7, 3},
	{10, 5}, {8, 5}, {12, 6},
}

// These tables have the codes for the coefficients, the numbers of zeros before them, and the absolute values.
var (
	RunCodes261 = [63]Code{
		{3, 2}, {4, 4}, {5, 5}, {6, 7}, {38, 8}, {33, 8}, {10, 10}, {29, 12}, {24, 12}, {19, 12},
		{16, 12}, {26, 13}, {25, 13}, {24, 13}, {23, 13}, {3, 3}, {6, 6}, {37, 8}, {12, 10}, {27, 12},
		{22, 13}, {21, 13}, {5, 4}, {4, 7}, {11, 10}, {20, 12}, {20, 13}, {7, 5}, {36, 8}, {28, 12},
		{19, 13}, {6, 5}, {15, 10}, {18, 12}, {7, 6}, {9, 10}, {18, 13}, {5, 6}, {30, 12}, {4, 6},
		{21, 12}, {7, 7}, {17, 12}, {5, 7}, {17, 13}, {39, 8}, {16, 13}, {35, 8}, {34, 8}, {32, 8},
		{14, 10}, {13, 10}, {8, 10}, {31, 12}, {26, 12}, {25, 12}, {23, 12}, {22, 12}, {31, 13}, {30, 13},
		{29, 13}, {28, 13}, {27, 13},
	}
	Runs261 = [63]uint8{
		0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1, 1, 1, 1, 1, 1, 1, 2, 2,
		2, 2, 2, 3, 3, 3, 3, 4, 4, 4, 5, 5, 5, 6, 6, 7, 7, 8, 8, 9, 9, 10, 10, 11,
		12, 13, 14, 15, 16, 17, 18, 19, 20, 21, 22, 23, 24, 25, 26,
	}
	Levels261 = [63]uint8{
		1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 1, 2, 3, 4, 5, 6, 7, 1, 2,
		3, 4, 5, 1, 2, 3, 4, 1, 2, 3, 1, 2, 3, 1, 2, 1, 2, 1, 2, 1, 2, 1, 2, 1,
		1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1,
	}
)
