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

// Package lossless contains the decoders for rare lossless audio formats: Bonk, OSQ, RKA, Shorten and WavArc.
package lossless

// product returns the sum of the products of coefficients and samples. The linear predictors of the formats use it.
//
// Parameters:
//   - taps: the coefficients.
//   - samples: the samples. There can be more samples than coefficients.
func product(taps, samples []int32) (sum int32) {
	for len(taps) >= 4 && len(samples) >= 4 {
		sum += taps[0]*samples[0] + taps[1]*samples[1] + taps[2]*samples[2] + taps[3]*samples[3]
		taps, samples = taps[4:], samples[4:]
	}
	samples = samples[:len(taps)]
	for i, tap := range taps {
		sum += tap * samples[i]
	}
	return sum
}
