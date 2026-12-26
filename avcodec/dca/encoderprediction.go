// Copyright (C) 2017 Daniil Cherednik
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

// Ported to Go from libavcodec/dcaadpcm.c, libavcodec/dcaadpcm.h and libavcodec/dcaenc.c in FFmpeg 9.1.

package dca

import (
	"math"
	"sync"
)

const (
	predictorBits  = 12 // The number of bits for the index of a predictor.
	predictorShift = 7  // The samples of the encoder have more bits after the point than the samples of a predictor.
)

// predictorProducts contains the products of each pair of coefficients of each predictor. A pair of different coefficients
// has the factor 2.
var predictorProducts = sync.OnceValue(func() *[len(predictors)][10]int32 {
	products := new([len(predictors)][10]int32)
	for i, coefficients := range predictors {
		n := 0
		for j, a := range coefficients {
			for k, b := range coefficients[j:] {
				product := int32(a) * int32(b)
				if k > 0 {
					product *= 2
				}
				products[i][n] = product
				n++
			}
		}
	}
	return products
})

// findPredictor selects a predictor, if the differences are much smaller than the samples.
func (s *encoderSubband) findPredictor() {
	const leastGain = 10
	largest := int32(0)
	for _, v := range s.samples {
		largest |= max(v, -v)
	}
	// The search uses 12 bits of each sample.
	reduced, small := s.samples, s.samples
	shift := uint(max(logarithm(uint32(largest))-11, 0))
	for i, v := range s.samples {
		reduced[i], small[i] = round(int64(v), predictorShift), round(int64(v), shift)
	}
	best := nearestPredictor(&small)

	var differences [encoderBlocks]int32
	signal, rest := int64(0), int64(0) // The energies of the samples and of the differences.
	for i := range differences {
		v := reduced[historySize+i]
		d := v - predictSample(&predictors[best], (*[historySize]int32)(reduced[i:]))
		differences[i] = d << predictorShift
		signal += int64(v) * int64(v)
		rest += int64(d) * int64(d)
	}
	if rest == 0 || signal/rest >= leastGain {
		s.predictor, s.coded = best, encoderTable().peak(differences[:])
	}
}

// nearestPredictor finds the predictor with the smallest differences. For the search, it uses the correlations of the
// samples, because they do not depend on the predictor.
//
// Parameters:
//   - samples: the samples.
func nearestPredictor(samples *[historySize + encoderBlocks]int32) int {
	// correlate multiplies the samples before the present ones, with a distance of j and k.
	correlate := func(j, k int) (sum int64) {
		for i := historySize; i < len(samples); i++ {
			sum += int64(samples[i-j]) * int64(samples[i-k])
		}
		return sum
	}
	energy := correlate(0, 0)
	var single [historySize]int64
	var pairs [10]int64
	n := 0
	for j := range historySize {
		single[j] = correlate(0, j+1)
		for k := j; k < historySize; k++ {
			pairs[n] = correlate(j+1, k+1)
			n++
		}
	}

	best, smallest := 0, int64(math.MaxInt64)
	products := predictorProducts()
	for i := range predictors {
		a, b := &predictors[i], &products[i]
		linear := int64(a[0])*single[0] + int64(a[1])*single[1] + int64(a[2])*single[2] + int64(a[3])*single[3]
		square := pairs[0]*int64(b[0]) + pairs[1]*int64(b[1]) + pairs[2]*int64(b[2]) + pairs[3]*int64(b[3]) +
			pairs[4]*int64(b[4]) + pairs[5]*int64(b[5]) + pairs[6]*int64(b[6]) +
			pairs[7]*int64(b[7]) + pairs[8]*int64(b[8]) + pairs[9]*int64(b[9])
		v := energy - 2*int64(round(linear, 13)) + int64(round(square, 26))
		if v = max(v, -v); v < smallest {
			best, smallest = i, v
		}
	}
	return best
}

// quantizeDifferences quantizes the samples of a subband with a predictor. Each prediction uses the samples in the decoder.
//
// Parameters:
//   - c: the result. The function sets the codes and the history.
//   - inverse: the inverse of the step size.
//   - decoder: the conversion in the decoder.
func (s *encoderSubband) quantizeDifferences(c *candidate, inverse inverse, decoder dequantizer) {
	peak := int64(encoderTable().levels[-s.coded])
	last := s.history
	for i, v := range s.samples[historySize:] {
		prediction := predictSample(&predictors[s.predictor], &last)
		difference := int64(v) - int64(prediction)<<predictorShift
		c.codes[i] = inverse.quantize(int32(min(max(difference, -peak), peak)))
		copy(last[:], last[1:])
		last[historySize-1] = prediction + decoder.sample(c.codes[i])
	}
	c.history = last
}

// keepHistory keeps the last samples of the frame for the predictors of the next one. These are the samples in the decoder,
// because the prediction is bad if the original samples are different.
func (s *encoderSubband) keepHistory() {
	s.history = s.chosen().history
	for i, v := range s.history {
		s.samples[i] = v << predictorShift
	}
}
