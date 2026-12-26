// Integer functions for ACELP and CELP speech codecs
// Copyright (c) 2008 Vladimir Voroshilov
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

// Ported to Go from libavcodec/celp_filters.c in FFmpeg 9.1.

package celp

import (
	"math"
	"math/bits"
)

// Rounding controls the last step of [SynthesizeInt16].
type Rounding struct {
	Add    int32 // It is added before the shift by 12 bits.
	Shift  uint  // The number of more bits that the result loses.
	Strict bool  // The function stops if a result is too large. Without it, the function uses the nearest value.
}

// SynthesizeInt16 does the same as [Synthesize] for integers. The coefficients have 12 bits after the point.
//
// Parameters:
//   - out: len(lpc) results from before, and then the space for len(in) results.
//   - in: the input. It can be the same memory as the space for the results.
//   - lpc: the coefficients.
//   - rounding: the last step.
//
// It returns false if it stopped.
func SynthesizeInt16(out, in, lpc []int16, rounding Rounding) bool {
	order := len(lpc)
	for n, v := range in {
		sum, past := rounding.Add, out[n:n+order]
		for i, f := range lpc {
			sum -= int32(f) * int32(past[order-1-i])
		}
		sum = (sum>>12 + int32(v)) >> rounding.Shift
		limited := ClipInt16(sum)
		if rounding.Strict && int32(limited) != sum {
			return false
		}
		out[n+order] = limited
	}
	return true
}

// ClipInt16 returns the nearest number with 16 bits.
//
// Parameters:
//   - v: the number.
func ClipInt16(v int32) int16 { return int16(min(max(v, math.MinInt16), math.MaxInt16)) }

// MixInt16 calculates the weighted sum of two blocks of integers. It calculates the samples in their order, thus a block can be a
// part of the result that the function already wrote.
//
// Parameters:
//   - dst: the result. It has the length of the blocks.
//   - a, b: the blocks.
//   - weightA, weightB: the factors.
//   - round: the number that is added to each sum.
//   - shift: the number of bits after the point in the factors.
func MixInt16(dst, a, b []int16, weightA, weightB int16, round int32, shift uint) {
	a, b = a[:len(dst)], b[:len(dst)]
	for i := range dst {
		dst[i] = ClipInt16((int32(a[i])*int32(weightA) + int32(b[i])*int32(weightB) + round) >> shift)
	}
}

// DotInt16 returns the sum of the products of two blocks of integers.
//
// Parameters:
//   - a, b: the blocks. The function uses len(a) numbers.
func DotInt16(a, b []int16) int64 {
	b = b[:len(a)]
	sum := int64(0)
	for i, v := range a {
		sum += int64(int32(v) * int32(b[i]))
	}
	return sum
}

// ClipInt32 returns the nearest number with 32 bits.
//
// Parameters:
//   - v: the number.
func ClipInt32(v int64) int32 { return int32(min(max(v, math.MinInt32), math.MaxInt32)) }

// Log2 returns the position of the highest bit of a number, or 0 for the number 0.
//
// Parameters:
//   - v: the number. The function uses it as a number without a sign.
func Log2(v int32) int { return bits.Len32(uint32(v)|1) - 1 }
