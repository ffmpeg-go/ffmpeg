// Vector functions of the AC-3 and E-AC-3 encoders
// Copyright (c) 2011 Justin Ruggles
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

// Ported to Go from libavcodec/ac3dsp.c in FFmpeg 9.1.

package ac3

import (
	"math"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/internal/kernel"
)

// These are the hot functions for groups of coefficients and exponents. All slices of one call have the same length.
var (
	// toFixed converts the coefficients in src to integers with 24 bits after the point.
	toFixed = kernel.New(toFixedPlain)

	// extractExponents calculates the exponents of the coefficients in src. An exponent is the number of zeros before the
	// first bit of a number with 24 bits.
	extractExponents = kernel.New(extractExponentsPlain)

	// minimum keeps the smaller one of each pair of exponents in dst.
	minimum = kernel.New(minimumPlain)

	// difference returns the sum of the absolute differences between the exponents of two blocks.
	difference = kernel.New(differencePlain)
)

// toFixedPlain is the plain version of toFixed.
func toFixedPlain(dst []int32, src []float32) {
	dst = dst[:len(src)]
	for i, v := range src {
		dst[i] = int32(int64(math.RoundToEven(float64(v * (1 << 24)))))
	}
}

// extractExponentsPlain is the plain version of extractExponents.
func extractExponentsPlain(dst []uint8, src []int32) {
	dst = dst[:len(src)]
	for i, v := range src {
		dst[i] = uint8(24 - bits.Len32(uint32(max(v, -v))))
	}
}

// minimumPlain is the plain version of minimum.
func minimumPlain(dst, src *[blockSize]uint8) {
	for i, v := range src {
		dst[i] = min(dst[i], v)
	}
}

// differencePlain is the plain version of difference.
func differencePlain(a, b *[blockSize]uint8) int {
	sum := 0
	for i, v := range a {
		d := int(v) - int(b[i])
		sum += max(d, -d)
	}
	return sum
}
