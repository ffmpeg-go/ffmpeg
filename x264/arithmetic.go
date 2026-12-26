// Arithmetic for the x264 encoder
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

// Ported to Go from common/common.h and common/osdep.h in x264 core 165, commit b35605ac.

package x264

import "math/bits"

// integer is the type of the numbers in the general functions.
type integer interface {
	~int | ~int8 | ~int16 | ~int32 | ~int64 | ~uint8 | ~uint16 | ~uint32
}

// clip limits a number.
//
// Parameters:
//   - v: the number.
//   - low, high: the limits.
func clip[T integer | ~float32 | ~float64](v, low, high T) T {
	if v < low {
		return low
	}
	if v > high {
		return high
	}
	return v
}

// clipSample limits a number to the values of a sample.
//
// Parameters:
//   - v: the number.
func clipSample[P sample](v int) P {
	most := mostOf[P]()
	if uint(v) > uint(most) {
		if v < 0 {
			return 0
		}
		return P(most)
	}
	return P(v)
}

// abs returns the absolute value.
//
// Parameters:
//   - v: the number.
func abs[T integer](v T) T {
	if v < 0 {
		return -v
	}
	return v
}

// toInt converts a condition to 0 or 1.
//
// Parameters:
//   - condition: the condition.
func toInt(condition bool) int {
	if condition {
		return 1
	}
	return 0
}

// median returns the middle one of three numbers.
//
// Parameters:
//   - a, b, c: the numbers.
func median(a, b, c int16) int16 { return max(min(a, b), min(max(a, b), c)) }

// medianVector returns the median of each component.
//
// Parameters:
//   - a, b, c: the vectors.
func medianVector(a, b, c vector) vector {
	return vector{median(a[0], b[0], c[0]), median(a[1], b[1], c[1])}
}

// log2 returns an approximate logarithm. The result is the same as in x264.
//
// Parameters:
//   - x: the number. It is not zero.
func log2(x uint32) float32 {
	fraction, exponent := log2Parts(x)
	return fraction + exponent
}

// log2Parts returns the two parts of an approximate logarithm. The order of the next additions changes the last bit of a result.
//
// Parameters:
//   - x: the number. It is not zero.
func log2Parts(x uint32) (fraction, exponent float32) {
	zeros := bits.LeadingZeros32(x)
	return log2Table[x<<zeros>>24&0x7F], log2Zeros[zeros]
}

// scaleFor converts a change of the quantizer to a factor with 8 bits for the fraction.
//
// Parameters:
//   - x: the change of the quantizer.
func scaleFor(x float32) int {
	i := int(float32(x*(-64.0/6.0)) + 512.5)
	switch {
	case i < 0:
		return 0
	case i > 1023:
		return 0xFFFF
	}
	return (int(exp2Table[i&63]) + 256) << (i >> 6) >> 8
}

// reduce divides two numbers by their greatest common divisor.
//
// Parameters:
//   - n, d: the numbers.
func reduce[T ~uint32 | ~uint64 | ~int64](n, d T) (T, T) {
	a, b := n, d
	if a == 0 || b == 0 {
		return n, d
	}
	for b != 0 {
		a, b = b, a%b
	}
	return n / a, d / a
}

// pick returns one of two values.
//
// Parameters:
//   - condition: selects the first value.
//   - yes, no: the values.
func pick[T any](condition bool, yes, no T) T {
	if condition {
		return yes
	}
	return no
}
