// difference of two rows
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

// Ported to Go from libavfilter/scene_sad.c and libavfilter/psnr.c in FFmpeg 9.1.

package pixels

import (
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/kernel"
)

// sumByteDifferences is the function [sumDifferences] for bytes.
var sumByteDifferences = kernel.New(sumDifferences[uint8])

// sumWordDifferences is the function [sumDifferences] for values with 16 bits.
var sumWordDifferences = kernel.New(sumDifferences[uint16])

// sumByteSquares is the function [sumSquares] for bytes.
var sumByteSquares = kernel.New(sumSquares[uint8])

// sumWordSquares is the function [sumSquares] for values with at most 15 bits.
var sumWordSquares = kernel.New(sumSquares[uint16])

// SumDifferences adds the absolute differences between two rows.
//
// Parameters:
//   - a, b: the rows. Their lengths must be equal.
//   - depth: the number of bits in a value. It must not be larger than 16.
func SumDifferences(a, b []byte, depth int) uint64 {
	if depth > 8 {
		return sumWordDifferences.Best(avutil.View[uint16](a), avutil.View[uint16](b))
	}
	return sumByteDifferences.Best(a, b)
}

// sumDifferences is [SumDifferences] for one type of values.
//
// Parameters:
//   - a, b: the rows.
func sumDifferences[T uint8 | uint16](a, b []T) (sum uint64) {
	b = b[:len(a)]
	for i, v := range a {
		sum += uint64(max(v, b[i]) - min(v, b[i]))
	}
	return sum
}

// SumSquares adds the squared differences between two rows.
//
// Parameters:
//   - a, b: the rows. Their lengths must be equal.
//   - depth: the number of bits in a value. It must not be larger than 16.
func SumSquares(a, b []byte, depth int) uint64 {
	if depth > 15 {
		return sumSquares(avutil.View[uint16](a), avutil.View[uint16](b))
	}
	if depth > 8 {
		return sumWordSquares.Best(avutil.View[uint16](a), avutil.View[uint16](b))
	}
	return sumByteSquares.Best(a, b)
}

// sumSquares is [SumSquares] for one type of values.
//
// Parameters:
//   - a, b: the rows.
func sumSquares[T uint8 | uint16](a, b []T) (sum uint64) {
	b = b[:len(a)]
	for i, v := range a {
		difference := int64(v) - int64(b[i])
		sum += uint64(difference * difference)
	}
	return sum
}
