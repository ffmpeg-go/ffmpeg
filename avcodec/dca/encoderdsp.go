// Copyright (C) 2008-2012 Alexander E. Patrakov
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

// Ported to Go from libavcodec/dcaenc.c in FFmpeg 9.1.

package dca

import "github.com/ffmpeg-go/ffmpeg/internal/kernel"

// These are the hot functions of the encoder.
var (
	// foldWindow multiplies samples with a window and adds the products that have the same position in groups of 64.
	foldWindow = kernel.New(foldWindowPlain)

	// sumProducts returns the sum of the products of two lists, with 3 more bits of space for the sum.
	sumProducts = kernel.New(sumProductsPlain)

	// addLevels adds signals to other signals. All values are levels in centibels.
	addLevels = kernel.New(addLevelsPlain)
)

// foldWindowPlain is the plain version of foldWindow.
//
// Parameters:
//   - dst: the sums.
//   - samples, window: the factors.
func foldWindowPlain(dst *[64]int32, samples, window *[512]int32) {
	for i, v := range samples {
		dst[i&63] += multiply(v, window[i], 32)
	}
}

// sumProductsPlain is the plain version of sumProducts.
//
// Parameters:
//   - a, b: the factors.
func sumProductsPlain(a, b *[coreSubbands]int32) int32 {
	sum := int32(0)
	for i, v := range a {
		sum += multiply(v, b[i], 32) >> 3
	}
	return sum
}

// addLevelsPlain is the plain version of addLevels.
//
// Parameters:
//   - dst: the first signals and the results.
//   - src: the second signals. It has the same length as dst.
//   - gain: the number to add to the values in src.
//   - additions: refer to encoderTables.
func addLevelsPlain(dst, src []int16, gain int16, additions *[256]int16) {
	src = src[:len(dst)]
	for i, a := range dst {
		b := src[i] + gain
		dst[i] = max(a, b) + additions[min(max(a, b)-min(a, b), 255)&255]
	}
}
