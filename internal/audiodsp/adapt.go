// Lossless audio DSP utils
// Copyright (c) 2007 Loren Merritt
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

// Ported to Go from libavcodec/lossless_audiodsp.c in FFmpeg 9.1.

package audiodsp

import "github.com/avsuite-go/ffmpeg/internal/kernel"

// Adapt calculates the sum of the products of two slices, and then changes the first one. Adaptive filters of lossless codecs use
// it. The parameters are:
//   - weights: the function multiplies them by the samples. Then it adds the steps to them.
//   - samples, steps: they have the same length as the weights, or are longer.
//   - direction: 1 to add the steps, -1 to subtract them, or 0.
var Adapt = kernel.New(adapt[int16])

// Adapt32 is [Adapt] for large samples.
var Adapt32 = kernel.New(adapt[int32])

// adapt is the plain version of [Adapt].
//
// Parameters: refer to Adapt.
func adapt[T int16 | int32](weights []int16, samples []T, steps []int16, direction int16) (sum int32) {
	samples, steps = samples[:len(weights)], steps[:len(weights)]
	for i, w := range weights {
		sum += int32(w) * int32(samples[i])
		weights[i] = w + direction*steps[i]
	}
	return sum
}

// Product returns the sum of the products of coefficients and samples. The linear predictors of lossless codecs use it. The parameters
// are:
//   - taps: the coefficients.
//   - samples: the samples. There can be more samples than coefficients.
var Product = kernel.New(product[int32, int32])

// Product16 is [Product] for small samples.
var Product16 = kernel.New(product[int16, int32])

// WideProduct is [Product] with a sum that has 64 bits.
var WideProduct = kernel.New(product[int32, int64])

// product is the plain version of [Product].
//
// Parameters: refer to Product.
func product[T int16 | int32, S int32 | int64](taps, samples []T) (sum S) {
	for len(taps) >= 4 && len(samples) >= 4 {
		sum += S(taps[0])*S(samples[0]) + S(taps[1])*S(samples[1]) + S(taps[2])*S(samples[2]) + S(taps[3])*S(samples[3])
		taps, samples = taps[4:], samples[4:]
	}
	samples = samples[:len(taps)]
	for i, tap := range taps {
		sum += S(tap) * S(samples[i])
	}
	return sum
}
