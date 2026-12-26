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

// predictorTable contains the values for the search of a predictor. Each list has one value for each predictor.
type predictorTable struct {
	coefficients [historySize][len(predictors)]int32
	products     [10][len(predictors)]int32 // The products of each pair of coefficients. Different coefficients have the factor 2.
}

// searchTable returns the table.
var searchTable = sync.OnceValue(func() *predictorTable {
	t := new(predictorTable)
	for i, coefficients := range predictors {
		n := 0
		for j, a := range coefficients {
			t.coefficients[j][i] = int32(a)
			for k, b := range coefficients[j:] {
				product := int32(a) * int32(b)
				if k > 0 {
					product *= 2
				}
				t.products[n][i] = product
				n++
			}
		}
	}
	return t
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
	correlations := newCorrelations(&small)
	best := nearestPredictor.Best(&correlations, searchTable())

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

// correlations contains the sums of the products of the samples and the samples before them. With these sums, the search for
// a predictor does not need the samples.
type correlations struct {
	energy int64              // The sum of the squares of the samples.
	single [historySize]int32 // The products of a sample and one of the samples before it.
	pairs  [10]int32          // The products of two samples before the present one, in the order of the products in the table.
}

// newCorrelations calculates the sums.
//
// Parameters:
//   - samples: the samples. They have a maximum of 12 bits and a sign.
func newCorrelations(samples *[historySize + encoderBlocks]int32) (c correlations) {
	// correlate multiplies the samples with a distance of j and k from the present one.
	correlate := func(j, k int) (sum int32) {
		for i := historySize; i < len(samples); i++ {
			sum += samples[i-j] * samples[i-k]
		}
		return sum
	}
	c.energy = int64(correlate(0, 0))
	n := 0
	for j := range historySize {
		c.single[j] = correlate(0, j+1)
		for k := j; k < historySize; k++ {
			c.pairs[n] = correlate(j+1, k+1)
			n++
		}
	}
	return c
}

// nearestPredictorPlain is the plain version of nearestPredictor.
//
// Parameters:
//   - c: the correlations of the samples.
//   - t: the table.
func nearestPredictorPlain(c *correlations, t *predictorTable) int {
	best, smallest := 0, int64(math.MaxInt64)
	for i := range predictors {
		linear, square := int64(0), int64(0)
		for j, v := range c.single {
			linear += int64(v) * int64(t.coefficients[j][i])
		}
		for j, v := range c.pairs {
			square += int64(v) * int64(t.products[j][i])
		}
		v := c.energy - 2*int64(round(linear, 13)) + int64(round(square, 26))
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
