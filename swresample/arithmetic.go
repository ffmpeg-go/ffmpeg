// arithmetic of each internal sample format
// Copyright (c) 2004-2012 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libswresample/resample.c, resample_template.c and rematrix_template.c in FFmpeg 9.1.

package swresample

import (
	"math"

	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/kernel"
)

// sample lists the types that the resampler can use for its calculations.
type sample interface {
	int16 | int32 | float32 | float64
}

// arithmetic contains the operations that are different for each type of sample.
type arithmetic[T sample] struct {
	format avutil.SampleFormat

	// coefficient converts a filter coefficient. The sum of the coefficients of a filter is 1.
	coefficient func(v, norm float64) T
	products    *kernel.Table[products[T]]

	// mix makes the function that calculates one output channel.
	mix func(m mix) mixer[T]

	// noise converts dither noise.
	noise func(v float64) T
	// dither adds noise to samples. If clip is true, the result stays in the range.
	dither func(dst, src, noise []T, clip bool)
	// scaled returns v*scale with the precision that FFmpeg has for the type.
	scaled func(v T, scale float32) float64
	// clip converts a value and keeps it in the range.
	clip func(v float64) T
}

// products calculates one output sample. Each function multiplies samples and filter coefficients.
type products[T sample] struct {
	// common uses one phase of the filter.
	//
	// Parameters:
	//   - src: the samples. It has the length of the filter.
	//   - filter: the coefficients. Its length is a multiple of 8, with zeros at the end.
	common func(src, filter []T) T

	// linear interpolates between two phases of the filter.
	//
	// Parameters:
	//   - src, filter, next: the samples and the coefficients of the two phases.
	//   - fraction, unit: the position between the phases is fraction/unit.
	linear func(src, filter, next []T, fraction, unit int) T
}

// mix describes how to calculate one output channel.
type mix struct {
	channels []int // The input channels, in the order of the additions.
	weights  []float64
	integers []int32 // The weights for integer samples. 32768 is a gain of 1.
	many     bool    // True for the general function of FFmpeg for three channels and more.
	clip     bool    // Keep integer samples in the range.
}

// mixer calculates one output channel.
//
// Parameters:
//   - dst: the output.
//   - src: the input channels in the order of [mix]. All have at least the length of dst.
type mixer[T sample] func(dst []T, src [][]T)

var (
	int16Arithmetic = arithmetic[int16]{
		format: avutil.SampleS16,
		coefficient: func(v, norm float64) int16 {
			return int16(limit(math.RoundToEven(float64(float32(v*(1<<15)/norm))), math.MinInt16, math.MaxInt16))
		},
		products: kernel.New(products[int16]{commonInt16, linearInt16}),
		mix: func(m mix) mixer[int16] {
			return func(dst []int16, src [][]int16) { mixInt16(dst, src, m.integers, m.clip) }
		},
		noise: func(v float64) int16 { return int16(v) },
		dither: func(dst, src, noise []int16, clip bool) {
			for i := range dst {
				sum := int32(src[i]) + int32(noise[i])
				if clip {
					sum = min(max(sum, math.MinInt16), math.MaxInt16)
				}
				dst[i] = int16(sum)
			}
		},
		scaled: func(v int16, scale float32) float64 { return float64(float32(v) * scale) },
		clip:   func(v float64) int16 { return int16(limit(v, math.MinInt16, math.MaxInt16)) },
	}

	int32Arithmetic = arithmetic[int32]{
		format: avutil.SampleS32,
		coefficient: func(v, norm float64) int32 {
			return int32(limit(math.RoundToEven(v*(1<<30)/norm), math.MinInt32, math.MaxInt32))
		},
		products: kernel.New(products[int32]{commonInt32, linearInt32}),
		mix: func(m mix) mixer[int32] {
			return func(dst []int32, src [][]int32) { mixInt32(dst, src, m.integers) }
		},
		noise: func(v float64) int32 { return int32(v) },
		dither: func(dst, src, noise []int32, _ bool) {
			for i := range dst {
				dst[i] = src[i] + noise[i]
			}
		},
		scaled: func(v int32, scale float32) float64 { return float64(float32(v) * scale) },
		clip:   func(v float64) int32 { return int32(limit(v, math.MinInt32, math.MaxInt32)) },
	}

	float32Arithmetic = newFloatArithmetic(avutil.SampleFloat, mixFloat32)
	float64Arithmetic = newFloatArithmetic(avutil.SampleDouble, mixFloat64)
)

// The functions that mix floating-point channels. The parameters are the same as for [mixFloat].
var (
	mixFloat32 = kernel.New(mixFloat[float32])
	mixFloat64 = kernel.New(mixFloat[float64])
)

// limit returns the value in the range from low to high that is nearest to v.
func limit(v, low, high float64) float64 { return min(max(v, low), high) }

// newFloatArithmetic returns the operations for a floating-point type.
//
// Parameters:
//   - format: the sample format of the type.
//   - mixers: the functions that mix channels.
func newFloatArithmetic[T float](format avutil.SampleFormat, mixers *kernel.Table[func([]T, [][]T, []T, T)]) arithmetic[T] {
	return arithmetic[T]{
		format:      format,
		coefficient: func(v, norm float64) T { return T(v / norm) },
		products:    kernel.New(products[T]{commonFloat[T], linearFloat[T]}),
		mix: func(m mix) mixer[T] {
			weights := make([]T, len(m.weights))
			for i, w := range m.weights {
				weights[i] = T(w)
			}
			// The general function of FFmpeg starts with zero. Then the sum of two negative zeros is a
			// positive zero. The addition of a negative zero has no effect.
			start := T(math.Copysign(0, -1))
			if m.many {
				start = 0
			}
			return func(dst []T, src [][]T) { mixers.Best(dst, src, weights, start) }
		},
		noise: func(v float64) T { return T(v) },
		dither: func(dst, src, noise []T, _ bool) {
			for i := range dst {
				dst[i] = src[i] + noise[i]
			}
		},
		scaled: func(v T, scale float32) float64 { return float64(v * T(scale)) },
		clip:   func(v float64) T { return T(v) },
	}
}

// The plain functions below add the products of even and odd samples separately, as FFmpeg does. The order of
// the additions changes the last bits of a floating-point result.
//
// A conversion such as T(a*b) prevents a fused operation, which has a different last bit.

// commonFloat is the function common of [products] for floating-point samples.
func commonFloat[T float](src, filter []T) T {
	filter = filter[:len(src)]
	var even, odd T
	i := 0
	for ; i+1 < len(src); i += 2 {
		even += T(src[i] * filter[i])
		odd += T(src[i+1] * filter[i+1])
	}
	if i < len(src) {
		even += T(src[i] * filter[i])
	}
	return even + odd
}

// linearFloat is the function linear of [products] for floating-point samples.
func linearFloat[T float](src, filter, next []T, fraction, unit int) T {
	filter, next = filter[:len(src)], next[:len(src)]
	var a, b T
	for i, v := range src {
		a += T(v * filter[i])
		b += T(v * next[i])
	}
	return T(float64(a) + float64(float64(b-a)*(1/float64(unit))*float64(fraction)))
}

// commonInt16 is the function common of [products] for 16-bit samples.
func commonInt16(src, filter []int16) int16 {
	filter = filter[:len(src)]
	sum := int64(1 << 14)
	for i, v := range src {
		sum += int64(v) * int64(filter[i])
	}
	return int16(min(max(sum>>15, math.MinInt16), math.MaxInt16))
}

// linearInt16 is the function linear of [products] for 16-bit samples.
func linearInt16(src, filter, next []int16, fraction, unit int) int16 {
	filter, next = filter[:len(src)], next[:len(src)]
	a, b := int32(1<<14), int32(1<<14)
	for i, v := range src {
		a += int32(v) * int32(filter[i])
		b += int32(v) * int32(next[i])
	}
	return interpolateInt16(a, b, fraction, unit)
}

// interpolateInt16 completes [linearInt16].
//
// Parameters:
//   - a, b: the sums of the products for the two phases.
//   - fraction, unit: the position between the phases is fraction/unit.
func interpolateInt16(a, b int32, fraction, unit int) int16 {
	a += int32(int64(b-a) * int64(fraction) / int64(unit))
	return int16(min(max(a>>15, math.MinInt16), math.MaxInt16))
}

// commonInt32 is the function common of [products] for 32-bit samples.
func commonInt32(src, filter []int32) int32 {
	filter = filter[:len(src)]
	sum := int64(1 << 29)
	for i, v := range src {
		sum += int64(v) * int64(filter[i])
	}
	return int32(min(max(sum>>30, math.MinInt32), math.MaxInt32))
}

// linearInt32 is the function linear of [products] for 32-bit samples.
func linearInt32(src, filter, next []int32, fraction, unit int) int32 {
	filter, next = filter[:len(src)], next[:len(src)]
	a, b := int64(1<<29), int64(1<<29)
	for i, v := range src {
		a += int64(v) * int64(filter[i])
		b += int64(v) * int64(next[i])
	}
	a += (b - a) / int64(unit) * int64(fraction)
	return int32(min(max(a>>30, math.MinInt32), math.MaxInt32))
}

// mixFloat calculates the weighted sum of some channels.
//
// Parameters:
//   - dst: the output.
//   - src: the input channels.
//   - weights: the gain of each input channel.
//   - start: the value that the function adds to the first product.
func mixFloat[T float](dst []T, src [][]T, weights []T, start T) {
	// The usual numbers of channels have their own loops, because the inner loop takes much time.
	switch len(src) {
	case 1:
		a, wa := src[0][:len(dst)], weights[0]
		for i := range dst {
			dst[i] = T(a[i]*wa) + start
		}
	case 2:
		a, b, wa, wb := src[0][:len(dst)], src[1][:len(dst)], weights[0], weights[1]
		for i := range dst {
			dst[i] = T(a[i]*wa) + start + T(b[i]*wb)
		}
	default:
		for i := range dst {
			sum := T(src[0][i]*weights[0]) + start
			for c := 1; c < len(src); c++ {
				sum += T(src[c][i] * weights[c])
			}
			dst[i] = sum
		}
	}
}

// mixInt16 calculates the weighted sum of some channels.
//
// Parameters:
//   - dst: the output.
//   - src: the input channels.
//   - weights: the gain of each input channel. 32768 is a gain of 1.
//   - clip: keep the result in the range. If not, a large result has a different sign, as in FFmpeg.
func mixInt16(dst []int16, src [][]int16, weights []int32, clip bool) {
	for i := range dst {
		sum := int32(1 << 14)
		for c, w := range weights {
			sum += int32(src[c][i]) * w
		}
		sum >>= 15
		if clip {
			sum = min(max(sum, math.MinInt16), math.MaxInt16)
		}
		dst[i] = int16(sum)
	}
}

// mixInt32 calculates the weighted sum of some channels.
//
// Parameters: refer to [mixInt16].
func mixInt32(dst []int32, src [][]int32, weights []int32) {
	for i := range dst {
		sum := int64(1 << 14)
		for c, w := range weights {
			sum += int64(src[c][i]) * int64(w)
		}
		dst[i] = int32(sum >> 15)
	}
}
