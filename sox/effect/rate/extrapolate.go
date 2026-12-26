// Effect: change sample rate  Copyright (c) 2008,12 robs@users.sourceforge.net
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

// Ported to Go from src/rate.c in sox_ng 14.9.0.1.

package rate

import (
	"math"

	"github.com/avsuite-go/ffmpeg/internal/libm"
	"github.com/avsuite-go/ffmpeg/sox/effect"
)

// extension gives the amount of sound to calculate before the start and after the end. A filter makes less noise at these
// places if the sound does not start or stop suddenly.
type extension struct {
	length     int // The number of input samples.
	skipLength int // The number of output samples for them.
	unit       int // The length is a multiple of this.
}

// newExtension calculates the lengths for approximately 50 ms.
//
// Parameters:
//   - in, out: the sample rates.
func newExtension(in, out int) extension {
	divisor := in
	for rest := out; rest != 0; {
		divisor, rest = rest, divisor%rest
	}
	unit := in / divisor
	count := max(in/20/unit, 1)
	return extension{count * unit, count * (out / divisor), unit}
}

// limit returns the length to calculate for a short sound.
//
// Parameters:
//   - samples: the length of the sound.
func (e extension) limit(samples int) int {
	if samples >= e.length {
		return e.length
	}
	return min(max(samples/e.unit, 1)*e.unit, samples)
}

// maxOrder is the maximum number of coefficients of the prediction.
const maxOrder = 512

// extrapolate calculates how the sound continues, with a linear prediction. The level of the new sound decreases to zero.
// The number of new samples is equal to the number of samples.
//
// Parameters:
//   - samples: the samples.
func extrapolate(samples []int32) []int32 {
	n := len(samples)
	work := make([]float64, 2*n)
	for i, v := range samples {
		work[i] = float64(v) / effect.Scale
	}
	predictor := predict(work[:n], min(maxOrder, (n-1)/2))
	for i := n; i < len(work); i++ {
		sum := 0.
		for j, c := range predictor {
			sum -= float64(work[i-1-j] * c)
		}
		work[i] = sum
	}

	// The window is the second half of a period of a cosine. Each value depends on the two before it.
	step := 2 * libm.Cos(math.Pi/float64(n))
	current, last := 1., .5*step
	result := make([]int32, n)
	var clips int64 // The user does not get these samples.
	for i := range result {
		if i > 0 {
			current, last = float64(step*current)-last, current
		}
		result[i] = effect.Truncate(work[n+i]*effect.Scale*(.5+float64(.5*current)), &clips)
	}
	return result
}

// predict calculates the coefficients of a linear prediction from the autocorrelation.
//
// Parameters:
//   - data: the signal.
//   - order: the number of coefficients.
func predict(data []float64, order int) []float64 {
	const (
		smallOrder = 64 // Up to this order, the window for the autocorrelation has an effect.
		damping    = .999
	)
	unit := float32(.008) // The float32 product gives the same value as the C version.
	correlation := make([]float64, order+1)
	for lag := range correlation {
		sum := 0.
		late := data[lag:]
		early := data[:len(late)]
		for i, v := range late {
			sum += float64(v * early[i])
		}
		if order <= smallOrder {
			sum -= float64(sum * float64(unit*unit) * float64(lag) * float64(lag))
		}
		correlation[lag] = sum
	}

	c := make([]float64, order)
	remaining := float64(correlation[0] * (1 + 1e-12)) // The noise is at -200 dB.
	limit := float64(1e-11*correlation[0]) + 1e-12
	for i := range c {
		if remaining < limit {
			break
		}
		r := -correlation[i+1]
		for j, v := range c[:i] {
			r -= float64(v * correlation[i-j])
		}
		r /= remaining
		c[i] = r
		for j := range i / 2 {
			first, second := c[j], c[i-1-j]
			c[j] += float64(r * second)
			c[i-1-j] += float64(r * first)
		}
		if i&1 == 1 {
			c[i/2] += float64(c[i/2] * r)
		}
		remaining *= 1 - float64(r*r)
	}
	if order <= smallOrder {
		level := damping
		for i := range c {
			c[i] *= level
			level *= damping
		}
	}
	return c
}
