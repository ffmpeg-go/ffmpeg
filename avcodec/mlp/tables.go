// MLP codec common code
// Copyright (c) 2007-2008 Ian Caulfield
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

// Ported to Go from libavcodec/mlp.c and libavcodec/mlpdec.c in FFmpeg 9.1.

package mlp

import "github.com/avsuite-go/ffmpeg/internal/bitio"

// residualCodes has the variable-length codes for the high bits of the residual.
var residualCodes = func() (tables [3]*bitio.VLC) {
	// The tables have the same codes for small and large values. Only the codes in the center are different.
	centers := [3][]bitio.Code{
		{{Bits: 4, Length: 3}, {Bits: 5, Length: 3}, {Bits: 6, Length: 3}, {Bits: 7, Length: 3}},
		{{Bits: 2, Length: 2}, {Bits: 3, Length: 2}},
		{{Bits: 1, Length: 1}},
	}
	for i, center := range centers {
		var codes []bitio.Code
		for length := 9; length >= 3; length-- {
			codes = append(codes, bitio.Code{Bits: 1, Length: length})
		}
		codes = append(codes, center...)
		for length := 3; length <= 9; length++ {
			codes = append(codes, bitio.Code{Bits: 1<<(length-2) + 1, Length: length})
		}
		for symbol := range codes {
			codes[symbol].Symbol = int32(symbol)
		}
		tables[i] = bitio.MustVLC(9, codes)
	}
	return tables
}()

// noiseTable has the noise for the matrices of a TrueHD stream.
var noiseTable = [256]int8{
	30, 51, 22, 54, 3, 7, -4, 38, 14, 55, 46, 81, 22, 58, -3, 2,
	52, 31, -7, 51, 15, 44, 74, 30, 85, -17, 10, 33, 18, 80, 28, 62,
	10, 32, 23, 69, 72, 26, 35, 17, 73, 60, 8, 56, 2, 6, -2, -5,
	51, 4, 11, 50, 66, 76, 21, 44, 33, 47, 1, 26, 64, 48, 57, 40,
	38, 16, -10, -28, 92, 22, -18, 29, -10, 5, -13, 49, 19, 24, 70, 34,
	61, 48, 30, 14, -6, 25, 58, 33, 42, 60, 67, 17, 54, 17, 22, 30,
	67, 44, -9, 50, -11, 43, 40, 32, 59, 82, 13, 49, -14, 55, 60, 36,
	48, 49, 31, 47, 15, 12, 4, 65, 1, 23, 29, 39, 45, -2, 84, 69,
	0, 72, 37, 57, 27, 41, -15, -16, 35, 31, 14, 61, 24, 0, 27, 24,
	16, 41, 55, 34, 53, 9, 56, 12, 25, 29, 53, 5, 20, -20, -8, 20,
	13, 28, -3, 78, 38, 16, 11, 62, 46, 29, 21, 24, 46, 65, 43, -23,
	89, 18, 74, 21, 38, -12, 19, 12, -19, 8, 15, 33, 4, 57, 9, -8,
	36, 35, 26, 28, 7, 83, 63, 79, 75, 11, 3, 87, 37, 47, 34, 40,
	39, 19, 20, 42, 27, 34, 39, 77, 13, 42, 59, 64, 45, -1, 32, 37,
	45, -5, 53, -6, 7, 36, 50, 23, 6, 32, 9, -21, 18, 71, 27, 52,
	-25, 31, 35, 42, -1, 68, 63, 52, 26, 43, 66, 37, 41, 25, 40, 70,
}
