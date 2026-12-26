// LPC utility code
// Copyright (c) 2006  Justin Ruggles <justin.ruggles@gmail.com>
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

// Ported to Go from libavcodec/lpc.c, libavcodec/lpc.h and libavcodec/lpc_functions.h in FFmpeg 9.1.

// Package lpc calculates filters that predict an audio sample from the samples before it.
package lpc

import (
	"math"

	"github.com/avsuite-go/ffmpeg/internal/kernel"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

// MinOrder and MaxOrder are the limits of the number of coefficients in a filter.
const (
	MinOrder = 1
	MaxOrder = 32
)

// Type is a method to calculate the coefficients.
type Type int

// These are the values of [Type].
const (
	Default  Type = iota - 1 // The encoder selects the method.
	None                     // No prediction.
	Fixed                    // Constant filters. The encoder has them.
	Levinson                 // The Levinson-Durbin recursion.
	Cholesky                 // The factorization by Cholesky, in several passes.
	typeCount
)

// MaxType is the last [Type].
const MaxType = typeCount - 1

// Search is a method to find the best number of coefficients.
type Search int

// These are the values of [Search].
const (
	Estimate   Search = iota // Use the reflection coefficients.
	TwoLevel                 // Try 2, 4 or 8 different orders.
	FourLevel                //
	EightLevel               //
	Full                     // Try all orders.
	Logarithmic
)

// Coefficients holds the filters of all orders. Element i has the filter with i+1 coefficients.
type Coefficients struct {
	Values [MaxOrder][MaxOrder]int32
	Shift  [MaxOrder]int // The number of bits that the sum must be shifted to the right.
}

// Settings contains the parameters of an analysis.
type Settings struct {
	Type               Type // Levinson or Cholesky.
	Search             Search
	Passes             int // The number of passes for Cholesky.
	MinOrder, MaxOrder int
	Precision          int // The size of a coefficient in bits.
	MinShift, MaxShift int
	ZeroShift          int // The shift for a filter whose coefficients are all zero.
}

// margin is the number of zeros before the first sample. The vector functions read them.
const margin = 64

// Analyzer calculates the filters for blocks of samples. The zero value can be used.
type Analyzer struct {
	buffer []float64
	models [2]leastSquares
}

// window returns memory for the samples after the window function. There are zeros before and after it.
//
// Parameters:
//   - size: the number of samples.
func (a *Analyzer) window(size int) (padded, samples []float64) {
	if need := size + margin + 2; len(a.buffer) < need {
		a.buffer = make([]float64, need)
	}
	clear(a.buffer[margin+size:])
	return a.buffer[:margin+size], a.buffer[margin:][:size]
}

// Analyze calculates filters for a block of samples and returns the best order. If the method of the search is not
// Estimate, the result is the largest order, and the function calculates the filters of all orders.
//
// Parameters:
//   - samples: the samples.
//   - s: the parameters of the analysis.
//   - filters: the function writes the filters here.
func (a *Analyzer) Analyze(samples []int32, s *Settings, filters *Coefficients) int {
	var (
		reference [MaxOrder]float64
		lpc       [MaxOrder][MaxOrder]float64
	)
	pass, passes := 0, s.Passes
	if passes <= 0 {
		passes = 2
	}
	if s.Type == Levinson || passes > 1 {
		padded, windowed := a.window(len(samples))
		welch(windowed, samples)
		var correlation [MaxOrder + 1]float64
		autocorrelate.Best(correlation[:s.MaxOrder+1], padded)
		recurse(correlation[:s.MaxOrder+1], &lpc)
		for i := range s.MaxOrder {
			reference[i] = math.Abs(lpc[i][i])
		}
		pass++
	}
	if s.Type == Cholesky {
		a.refine(samples, s.MaxOrder, pass, passes, &lpc, &reference)
	}

	order, first := s.MaxOrder, s.MinOrder-1
	if s.Search == Estimate {
		order = bestOrder(reference[:], s.MinOrder, s.MaxOrder)
		first = order - 1
	}
	for i := first; i < order; i++ {
		filters.Shift[i] = quantize(filters.Values[i][:i+1], lpc[i][:i+1], s)
	}
	return order
}

// refine calculates the filters with the factorization by Cholesky.
//
// Parameters:
//   - samples: the samples.
//   - order: the largest order.
//   - pass, passes: the number of the first pass and the number after the last pass.
//   - lpc: the filters of the last pass. The function replaces them.
//   - reference: the function writes the reflection coefficients here.
func (a *Analyzer) refine(samples []int32, order, pass, passes int, lpc *[MaxOrder][MaxOrder]float64, reference *[MaxOrder]float64) {
	if pass > 0 {
		for j := range order {
			a.models[0].coefficients[order-1][j] = -lpc[order-1][j]
		}
	}
	weight := 0.0
	var variables [MaxOrder + 1]float64
	for ; pass < passes; pass++ {
		m, last := &a.models[pass&1], &a.models[(pass-1)&1]
		*m = leastSquares{count: order}
		weight = 0
		for i := order; i < len(samples); i++ {
			for j := range order + 1 {
				variables[j] = float64(samples[i-j])
			}
			if pass == 0 {
				weight++
			} else {
				// A sample with a large error gets a small weight.
				e := last.evaluate(variables[1:], order-1)
				e = float64(int(512)>>pass) + math.Abs(e-variables[0])
				inverse := 1 / e
				root := math.Sqrt(inverse)
				for j := range order + 1 {
					variables[j] *= root
				}
				weight += inverse
			}
			m.update(variables[:order+1])
		}
		m.solve(0.001, 0)
	}
	m := &a.models[(pass-1)&1]
	for i := range order {
		for j := range order {
			lpc[i][j] = -m.coefficients[i][j]
		}
		reference[i] = math.Sqrt(m.variance[i]/weight) * float64(len(samples)-order) / 4000
	}
	for i := order - 1; i > 0; i-- {
		reference[i] = reference[i-1] - reference[i]
	}
}

// Reflection calculates the reflection coefficients of a block of samples.
//
// Parameters:
//   - dst: the function fills it. Its length is the order.
//   - samples: the samples.
func (a *Analyzer) Reflection(dst []float64, samples []int32) {
	padded, windowed := a.window(len(samples))
	welch(windowed, samples)
	var correlation [MaxOrder + 1]float64
	autocorrelate.Best(correlation[:len(dst)+1], padded)
	reflect(dst, nil, correlation[:len(dst)+1])
}

// Hann returns the window function of Hann.
//
// Parameters:
//   - n: the number of samples, which is not less than 2.
func Hann(n int) []float64 {
	weights := make([]float64, n)
	for i := range n/2 + 1 {
		// If the number is even, the last two values replace those of the step before. The rounding is not the same.
		weights[i] = 0.5 - float64(0.5*libm.Cos(2*math.Pi*float64(i)/float64(n-1)))
		weights[n-1-i] = weights[i]
	}
	return weights
}

// ReflectionFloat calculates the reflection coefficients of samples that are not integers. The result is the gain of the
// prediction. It is not a number if the samples are zero.
//
// Parameters:
//   - dst: the function fills it. Its length is the order.
//   - samples: the samples.
//   - weights: the window function, which has the length of the samples, or nil to use all samples as they are.
func (a *Analyzer) ReflectionFloat(dst []float64, samples []float32, weights []float64) float64 {
	padded, windowed := a.window(len(samples))
	for i, v := range samples {
		windowed[i] = float64(v)
	}
	for i, weight := range weights {
		windowed[i] *= weight
	}
	var correlation [MaxOrder + 1]float64
	var errors [MaxOrder]float64
	autocorrelate.Best(correlation[:len(dst)+1], padded)
	reflect(dst, errors[:], correlation[:len(dst)+1])
	mean := 0.0
	for i := range dst {
		mean = (mean + errors[i]) / 2
	}
	if mean == 0 {
		return math.NaN()
	}
	return correlation[0] / mean
}

// welch multiplies samples by the window function of Welch.
//
// Parameters:
//   - dst: the function fills it.
//   - samples: the samples. The number is the same as in dst.
func welch(dst []float64, samples []int32) {
	n := len(samples)
	if n == 1 {
		dst[0] = 0
		return
	}
	half := n >> 1
	step := 2 / (float64(n) - 1)
	if n&1 != 0 {
		for i := range half {
			w := step - float64(i) - 1
			w = 1 - float64(w*w)
			dst[i] = float64(samples[i]) * w
			dst[n-1-i] = float64(samples[n-1-i]) * w
		}
		dst[half] = 0
		return
	}
	for i := range half {
		w := step - float64(half) + float64(i)
		w = 1 - float64(w*w)
		dst[half-1-i] = float64(samples[half-1-i]) * w
		dst[half+i] = float64(samples[half+i]) * w
	}
}

// autocorrelate calculates the sum of the products of each sample and the sample some positions before it.
//
// Parameters:
//   - dst: the function fills it. Element i is for a distance of i samples.
//   - padded: the samples, after a number of zeros.
//
// All versions add the products in the same order, thus their results are the same.
var autocorrelate = kernel.New(autocorrelatePlain)

// autocorrelatePlain is the plain version of [autocorrelate].
func autocorrelatePlain(dst, padded []float64) {
	for lag := range dst {
		sum := 1.0
		late := padded[margin:]
		early := padded[margin-lag:][:len(late)]
		for i, v := range late {
			sum += float64(v * early[i])
		}
		dst[lag] = sum
	}
}

// recurse is the recursion of Levinson and Durbin. It calculates the filters of all orders.
//
// Parameters:
//   - correlation: the result of autocorrelate. It has one more element than the largest order.
//   - lpc: the function writes the filters here.
func recurse(correlation []float64, lpc *[MaxOrder][MaxOrder]float64) {
	e, c := correlation[0], correlation[1:]
	last := &lpc[0]
	for i := range c {
		r := -c[i]
		for j := range i {
			r -= float64(last[j] * c[i-j-1])
		}
		if e != 0 {
			r /= e
		}
		e *= 1 - float64(r*r)
		lpc[i][i] = r
		for j := range (i + 1) >> 1 {
			f, b := last[j], last[i-1-j]
			lpc[i][j] = f + float64(r*b)
			lpc[i][i-1-j] = b + float64(r*f)
		}
		last = &lpc[i]
	}
}

// reflect is the recursion of Schur. It calculates the reflection coefficients.
//
// Parameters:
//   - dst: the function fills it. Its length is the order.
//   - errors: the function writes the error of each order here. It can be nil.
//   - correlation: the result of autocorrelate. It has one more element than dst.
func reflect(dst, errors, correlation []float64) {
	var a, b [MaxOrder]float64
	copy(a[:], correlation[1:])
	copy(b[:], correlation[1:])
	e := correlation[0]
	for i := range dst {
		if i > 0 {
			r := dst[i-1]
			for j := range len(dst) - i {
				b[j] = b[j+1] + float64(r*a[j])
				a[j] = float64(b[j+1]*r) + a[j]
			}
		}
		divisor := e
		if divisor == 0 {
			divisor = 1
		}
		dst[i] = -b[0] / divisor
		e += float64(b[0] * dst[i])
		if errors != nil {
			errors[i] = e
		}
	}
}

// quantize changes the coefficients of a filter to integers. The result is the shift.
//
// Parameters:
//   - dst: the function fills it.
//   - src: the coefficients. The function can change them.
//   - s: the parameters of the analysis.
func quantize(dst []int32, src []float64, s *Settings) int {
	largest := 0.0
	for _, v := range src {
		largest = max(largest, math.Abs(v))
	}
	if largest*float64(int(1)<<s.MaxShift) < 1 {
		clear(dst)
		return s.ZeroShift
	}
	limit := float64(int(1)<<(s.Precision-1) - 1)
	shift := s.MaxShift
	for largest*float64(int(1)<<shift) > limit && shift > s.MinShift {
		shift--
	}
	// A decoder does not support a shift to the left. Thus decrease the coefficients.
	if shift == 0 && largest > limit {
		scale := limit / largest
		for i := range src {
			src[i] *= scale
		}
	}
	// The error of a coefficient goes to the next one.
	rest := 0.0
	for i, v := range src {
		rest -= float64(v * float64(int(1)<<shift))
		// The C version rounds the number to 32 bits before it makes an integer.
		dst[i] = int32(min(max(math.RoundToEven(float64(float32(rest))), -limit), limit))
		rest -= float64(dst[i])
	}
	return shift
}

// bestOrder estimates the best number of coefficients.
//
// Parameters:
//   - reference: the reflection coefficients.
//   - low, high: the limits of the result.
func bestOrder(reference []float64, low, high int) int {
	for i := high - 1; i >= low-1; i-- {
		if reference[i] > 0.10 {
			return i + 1
		}
	}
	return low
}
