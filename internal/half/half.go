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

// Ported to Go from libavutil/half2float.h in FFmpeg 9.1.

// Package half converts numbers with 16 bits in the format IEEE 754 binary16.
package half

import "math"

// Float32 converts a number. The result is always exact.
//
// Parameters:
//   - h: the bits of the number.
func Float32(h uint16) float32 {
	const (
		infinity  = 0x7C00
		bias      = (127 - 15) << 23 // The difference between the exponents of the two formats.
		denormal  = 1.0 / (1 << 24)  // The smallest number.
		implicit  = 0x0400           // The smallest number with a normal exponent.
		magnitude = 0x7FFF
	)
	value := uint32(h & magnitude)
	var bits uint32
	switch {
	case value >= infinity:
		bits = value<<13 | 0xFF<<23
	case value >= implicit:
		bits = value<<13 + bias
	default:
		bits = math.Float32bits(float32(value) * denormal)
	}
	return math.Float32frombits(bits | uint32(h&^magnitude)<<16)
}
