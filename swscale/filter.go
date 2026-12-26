// filters that calculate each output line or column from some input lines or columns
// Copyright (C) 2001-2012 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libswscale/utils.c in FFmpeg 9.1.

package swscale

import (
	"errors"
	"math"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/internal/libm"
)

// filterBank holds the filter for each output position in one direction.
type filterBank struct {
	size         int     // The number of coefficients for each position.
	coefficients []int16 // The coefficients of position i start at i*size.
	positions    []int32 // The first input position for each output position.
	padded       []int16 // The coefficients with zeros, so that each filter has a multiple of vectorSize values.
	same         bool    // Each output sample is the input sample at the same position, and all coefficients are equal.
	short        []int16 // The same with shortSize values for each filter. It is empty if a filter has more coefficients.
}

// vectorSize is the number of coefficients that the accelerated functions use at the same time.
const vectorSize = 8

// shortSize is the number of coefficients that the fast functions use for each position if that is sufficient.
const shortSize = 4

// pad calculates the fields padded and short.
func (b *filterBank) pad() {
	size := b.paddedSize()
	b.padded = make([]int16, len(b.positions)*size)
	for i := range b.positions {
		copy(b.padded[i*size:], b.at(i))
	}
	b.same = b.size == 1
	for i, position := range b.positions {
		b.same = b.same && int(position) == i && b.coefficients[i] == b.coefficients[0]
	}
	if b.size <= shortSize {
		b.short = make([]int16, len(b.positions)*shortSize)
		for i := range b.positions {
			copy(b.short[i*shortSize:], b.at(i))
		}
	}
}

// paddedSize returns the number of coefficients of a filter in the field padded.
func (b *filterBank) paddedSize() int { return (b.size + vectorSize - 1) &^ (vectorSize - 1) }

// at returns the coefficients for an output position.
//
// Parameters:
//   - i: the output position.
func (b *filterBank) at(i int) []int16 { return b.coefficients[i*b.size : (i+1)*b.size] }

// groupsBefore returns the number of output positions that a function with vectors can calculate from the start of a
// row. It is a multiple of 4, and it is 0 if vectors are not useful.
//
// Parameters:
//   - count: the number of output positions.
//   - limit: the end of the input that the function can load.
func (b *filterBank) groupsBefore(count, limit int) int {
	if b.size == 1 {
		return 0
	}
	end := int32(limit - b.paddedSize())
	for count > 0 && b.positions[count-1] > end { // The positions do not decrease.
		count--
	}
	return count &^ 3
}

// axis describes the scaling in one direction.
type axis struct {
	source, target int   // The sizes.
	step           int64 // The distance in the input for one output position, multiplied by 65536.
	unity          int   // The sum of the coefficients of a filter.
	sourceOffset   int   // The position of the first input sample, in 1/256 of a sample.
	targetOffset   int   // The position of the first output sample, in 1/256 of a sample.
	algorithm      Flags // One flag that selects the algorithm.
	parameters     [2]float64
	accurate       bool      // The flags contain AccurateRounding.
	blur           []float64 // An additional filter for the input. It can be empty.
}

// errFilterTooLarge means that one filter is not sufficient, because the input is too large for the output.
var errFilterTooLarge = errors.New("the scaling filter is too large")

const (
	maximumFilterSize  = 256
	reductionThreshold = 0.002 // The largest part of a filter that the scaler can remove.
)

// roundedDivide returns the integer that is nearest to a/b.
func roundedDivide(a, b int64) int64 {
	if a >= 0 {
		return (a + b>>1) / b
	}
	return (a - b>>1) / b
}

// newFilterBank calculates the filters for one direction.
//
// Parameters:
//   - a: the description of the scaling.
func newFilterBank(a axis) (*filterBank, error) {
	ratio := max(bits.Len(uint(a.source/a.target))-1, 0)
	one := int64(1) << (54 - min(ratio, 8))
	size, positions, weights, err := a.weights(one)
	if err != nil {
		return nil, err
	}
	if len(a.blur) > 0 {
		size, weights = convolve(weights, positions, size, a.blur)
	}
	used := removeSmallWeights(weights, positions, size, one)
	limit := maximumFilterSize
	if a.accurate {
		limit = maximumFilterSize * 16 / 24
	}
	if used >= limit {
		return nil, errFilterTooLarge
	}
	for i := range a.target {
		copy(weights[i*used:(i+1)*used], weights[i*size:i*size+used])
	}
	size = used
	moveInside(weights[:a.target*size], positions, size, a.source)
	return quantize(weights[:a.target*size], positions, size, min(size, a.source), int64(a.unity)), nil
}

// weights calculates the filters before the rounding.
//
// Parameters:
//   - one: the integer that is the weight 1.
//
// The function returns the number of weights for each position, the first input positions and the weights.
func (a *axis) weights(one int64) (int, []int32, []int64, error) {
	positions := make([]int32, a.target)
	// start returns the input position for the output position 0. The shift 8 gives units of 1/65536 of a sample,
	// and the shift 7 gives half of that.
	start := func(shift int) int64 {
		return int64(a.targetOffset)*a.step>>shift - int64(a.sourceOffset)*(1<<(23-shift))>>7
	}
	if d := a.step - 0x10000; d < 10 && d > -10 && a.sourceOffset == a.targetOffset {
		weights := make([]int64, a.target)
		for i := range weights {
			weights[i], positions[i] = one, int32(i)
		}
		return 1, positions, weights, nil
	}
	if a.algorithm == Point {
		weights := make([]int64, a.target)
		x := start(8)
		for i := range weights {
			weights[i], positions[i] = one, int32((x+1<<15)>>16)
			x += a.step
		}
		return 1, positions, weights, nil
	}
	if a.step <= 1<<16 && a.algorithm == Area || a.algorithm == FastBilinear {
		weights := make([]int64, 2*a.target)
		x := start(8)
		for i := range positions {
			first := x >> 16
			positions[i] = int32(first)
			for j := range int64(2) {
				weights[2*i+int(j)] = max(one-magnitude((first+j)<<16-x)*(one>>16), 0)
			}
			x += a.step
		}
		return 2, positions, weights, nil
	}

	taps := map[Flags]int{Area: 1, Bicubic: 4, Bilinear: 2, Gauss: 8, Sinc: 20, Spline: 20, Experimental: 8}[a.algorithm]
	if a.algorithm == Lanczos {
		taps = int(math.Ceil(2 * a.parameter(0, 3)))
	}
	if taps <= 0 || taps > 50 {
		return 0, nil, nil, errors.New("the size of the scaling filter is not valid")
	}
	size := 1 + taps
	if a.step > 1<<16 {
		size = 1 + (taps*a.source+a.target-1)/a.target
	}
	size = max(min(size, a.source-2), 1)
	weight := a.kernel(one)
	weights := make([]int64, size*a.target)
	x := start(7)
	for i := range positions {
		first := (x - int64(size-2)<<16) / (1 << 17)
		positions[i] = int32(first)
		for j := range size {
			d := magnitude((first+int64(j))<<17-x) << 13
			if a.step > 1<<16 {
				d = d * int64(a.target) / int64(a.source)
			}
			weights[i*size+j] = weight(d)
		}
		x += 2 * a.step
	}
	return size, positions, weights, nil
}

// convolve joins the filters with a second filter. It changes the positions, and returns the new number of weights for
// each position and the new weights.
//
// Parameters:
//   - weights: the weights.
//   - positions: the first input positions.
//   - size: the number of weights for each position.
//   - vector: the second filter.
func convolve(weights []int64, positions []int32, size int, vector []float64) (int, []int64) {
	joined := size + len(vector) - 1
	result := make([]int64, joined*len(positions))
	for i := range positions {
		w, sums := weights[i*size:(i+1)*size], result[i*joined:(i+1)*joined]
		for k, factor := range vector {
			for j, v := range w {
				sums[k+j] = int64(float64(sums[k+j]) + float64(factor*float64(v)))
			}
		}
		positions[i] += int32((size-1)/2 - (joined-1)/2)
	}
	return joined, result
}

// GaussianVector returns the weights of a Gaussian blur. Their sum is 1.
//
// Parameters:
//   - deviation: the standard deviation in pixels.
//   - quality: the number of weights for each pixel of the deviation.
func GaussianVector(deviation, quality float64) []float64 {
	weights := make([]float64, int(float64(deviation*quality)+0.5)|1)
	middle := float64(float64(len(weights)-1) * 0.5)
	sum := 0.0
	for i := range weights {
		d := float64(i) - middle
		weights[i] = libm.Exp(-d*d/(2*deviation*deviation)) / math.Sqrt(2*deviation*math.Pi)
		sum += weights[i]
	}
	for i := range weights {
		weights[i] *= 1 / sum
	}
	return weights
}

// magnitude returns the absolute value of an integer.
func magnitude(v int64) int64 { return max(v, -v) }

// parameter returns a parameter of the algorithm.
//
// Parameters:
//   - i: the index of the parameter.
//   - fallback: the result if the caller did not set the parameter.
func (a *axis) parameter(i int, fallback float64) float64 {
	if a.parameters[i] != DefaultParameter {
		return a.parameters[i]
	}
	return fallback
}

// kernel returns the function that gives the weight for a distance. The distance is multiplied by 1<<30.
//
// Parameters:
//   - one: the integer that is the weight 1.
func (a *axis) kernel(one int64) func(d int64) int64 {
	// real makes a kernel from a function of real numbers.
	real := func(f func(x float64) float64) func(int64) int64 {
		return func(d int64) int64 { return int64(f(float64(d)*(1.0/(1<<30))) * float64(one)) }
	}
	switch a.algorithm {
	case Bicubic:
		return a.bicubic(one)
	case Experimental:
		power := a.parameter(0, 1)
		return real(func(x float64) float64 {
			c := -1.0
			if x < 1 {
				c = libm.Cos(x * math.Pi)
			}
			return float64(math.Copysign(math.Pow(math.Abs(c), power), c)*0.5) + 0.5
		})
	case Area:
		return func(d int64) int64 {
			d = (d - 1<<29) * a.step
			switch {
			case d < -(1 << 45):
				return 1 << 46 * (one >> 46)
			case d < 1<<45:
				return (1<<45 - d) * (one >> 46)
			}
			return 0
		}
	case Gauss:
		p := a.parameter(0, 3)
		return real(func(x float64) float64 { return math.Exp2(-p * x * x) })
	case Sinc:
		return real(func(x float64) float64 {
			if x == 0 {
				return 1
			}
			return libm.Sin(x*math.Pi) / (x * math.Pi)
		})
	case Lanczos:
		p := a.parameter(0, 3)
		return real(func(x float64) float64 {
			if x == 0 {
				return 1
			}
			if x > p {
				return 0
			}
			return libm.Sin(x*math.Pi) * libm.Sin(x*math.Pi/p) / (x * x * math.Pi * math.Pi / p)
		})
	case Spline:
		const p = -2.196152422706632
		return real(func(x float64) float64 { return spline(1, 0, p, -p-1, x) })
	}
	return func(d int64) int64 { return max(1<<30-d, 0) * (one >> 30) }
}

// bicubic returns the kernel of the cubic filters of Mitchell and Netravali.
//
// Parameters:
//   - one: the integer that is the weight 1.
func (a *axis) bicubic(one int64) func(d int64) int64 {
	b := int64(a.parameter(0, 0) * (1 << 24))
	c := int64(a.parameter(1, 0.6) * (1 << 24))
	divisor := int64(1<<54) / one
	return func(d int64) int64 {
		if d >= 1<<31 {
			return 0
		}
		square := d * d >> 30
		cube := square * d >> 30
		if d < 1<<30 {
			return ((12<<24-9*b-6*c)*cube + (-18<<24+12*b+6*c)*square + (6<<24-2*b)<<30) / divisor
		}
		return ((-b-6*c)*cube + (6*b+30*c)*square + (-12*b-48*c)*d + (8*b+24*c)<<30) / divisor
	}
}

// spline returns the value of a natural cubic spline.
//
// Parameters:
//   - a, b, c, d: the coefficients of the first section.
//   - x: the distance from the start of the section.
func spline(a, b, c, d, x float64) float64 {
	for x > 1 {
		a, b, c, d = 0, b+float64(2.0*c)+float64(3.0*d), c+float64(3.0*d), -b-float64(3.0*c)-float64(6.0*d)
		x--
	}
	return float64((float64((float64(d*x)+c)*x)+b)*x) + a
}

// removeSmallWeights moves the filters to the left if their first weights are almost zero. It returns the number of
// weights that the filters need.
//
// Parameters:
//   - weights: the weights.
//   - positions: the first input positions.
//   - size: the number of weights for each position.
//   - one: the integer that is the weight 1.
func removeSmallWeights(weights []int64, positions []int32, size int, one int64) int {
	limit := reductionThreshold * float64(one)
	needed := 0
	for i := len(positions) - 1; i >= 0; i-- {
		w := weights[i*size : (i+1)*size]
		removed := int64(0)
		for range w {
			removed += magnitude(w[0])
			// The first positions must always increase.
			if float64(removed) > limit || i < len(positions)-1 && positions[i] >= positions[i+1] {
				break
			}
			copy(w, w[1:])
			w[size-1] = 0
			positions[i]++
		}
		count := size
		removed = 0
		for j := size - 1; j > 0; j-- {
			removed += magnitude(w[j])
			if float64(removed) > limit {
				break
			}
			count--
		}
		needed = max(needed, count)
	}
	return needed
}

// moveInside changes the filters that use positions outside the input. These filters then use the first or last
// position more than one time.
//
// Parameters:
//   - weights: the weights.
//   - positions: the first input positions.
//   - size: the number of weights for each position.
//   - source: the size of the input.
func moveInside(weights []int64, positions []int32, size, source int) {
	for i := range positions {
		w := weights[i*size : (i+1)*size]
		if first := int(positions[i]); first < 0 {
			for j := 1; j < size; j++ {
				left := max(j+first, 0)
				v := w[j]
				w[j] = 0
				w[left] += v
			}
			positions[i] = 0
		}
		if first := int(positions[i]); first+size > source {
			shift := first + min(size-source, 0)
			outside := int64(0)
			for j := size - 1; j >= 0; j-- {
				if first+j >= source {
					outside += w[j]
					w[j] = 0
				}
			}
			for j := size - 1; j >= 0; j-- {
				if j < shift {
					w[j] = 0
				} else {
					w[j] = w[j-shift]
				}
			}
			positions[i] -= int32(shift)
			w[source-1-int(positions[i])] += outside
		}
	}
}

// quantize converts the weights to 16-bit coefficients with a constant sum.
//
// Parameters:
//   - weights: the weights.
//   - positions: the first input positions.
//   - size: the number of weights for each position.
//   - count: the number of coefficients for each position.
//   - unity: the sum of the coefficients.
func quantize(weights []int64, positions []int32, size, count int, unity int64) *filterBank {
	bank := &filterBank{size: count, coefficients: make([]int16, len(positions)*count), positions: positions}
	for i := range positions {
		w := weights[i*size : (i+1)*size]
		sum := int64(0)
		for _, v := range w {
			sum += v
		}
		if sum = (sum + unity/2) / unity; sum == 0 {
			sum = 1
		}
		remainder := int64(0)
		for j, v := range w[:count] {
			v += remainder
			rounded := roundedDivide(v, sum)
			bank.coefficients[i*count+j] = int16(rounded)
			remainder = v - rounded*sum
		}
	}
	bank.pad()
	return bank
}
