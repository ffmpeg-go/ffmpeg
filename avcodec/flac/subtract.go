// Copyright (c) 2012 Mans Rullgard <mans@mansr.com>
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

// Ported to Go from libavcodec/flacencdsp.c and libavcodec/lpc_template.c in FFmpeg 9.1.

package flac

import (
	"math"

	"github.com/avsuite-go/ffmpeg/internal/bitio"
	"github.com/avsuite-go/ffmpeg/internal/kernel"
)

// subtract is a function that calculates the difference between each sample and its prediction.
//
// Parameters:
//   - dst: the function fills it. The first samples have no prediction, thus the function copies them.
//   - src: the samples. The number is the same as in dst.
//   - filter: the coefficients. The first one is for the newest sample.
//   - shift: the number of bits to remove from the sums.
type subtract func(dst, src, filter []int32, shift int)

// These are the versions for sums of 32 and 64 bits.
var (
	subtract16 = kernel.New[subtract](subtract16Plain)
	subtract32 = kernel.New[subtract](subtract32Plain)
)

// subtract16Plain is the plain version of subtract16.
//
// Parameters: refer to [subtract].
func subtract16Plain(dst, src, filter []int32, shift int) {
	order := len(filter)
	copy(dst, src[:order])
	for i := order; i < len(src); i++ {
		past := src[i-order:][:order]
		sum := int32(0)
		for j, c := range filter {
			sum += c * past[len(past)-1-j]
		}
		dst[i] = src[i] - sum>>shift
	}
}

// subtract32Plain is the plain version of subtract32.
//
// Parameters: refer to [subtract].
func subtract32Plain(dst, src, filter []int32, shift int) {
	copy(dst, src[:len(filter)])
	for i := len(filter); i < len(src); i++ {
		sum := predictSample(src, filter, i) >> shift
		dst[i] = src[i] - int32(min(max(sum, math.MinInt32), math.MaxInt32))
	}
}

// predictSample returns the sum of the products for one sample.
//
// Parameters:
//   - src: the samples.
//   - filter: the coefficients.
//   - i: the index of the sample.
func predictSample[T int32 | int64](src []T, filter []int32, i int) int64 {
	past := src[i-len(filter):][:len(filter)]
	sum := int64(0)
	for j, c := range filter {
		sum += int64(c) * int64(past[len(past)-1-j])
	}
	return sum
}

// subtractChecked calculates the same difference as [subtract]. It stops and returns false if a difference is too large for
// the format.
//
// Parameters:
//   - dst, src, filter, shift: refer to subtract.
func subtractChecked[T int32 | int64](dst []int32, src []T, filter []int32, shift int) bool {
	for i, v := range src[:len(filter)] {
		dst[i] = int32(v)
	}
	for i := len(filter); i < len(src); i++ {
		d := int64(src[i]) - predictSample(src, filter, i)>>shift
		if d <= math.MinInt32 || d > math.MaxInt32 {
			return false
		}
		dst[i] = int32(d)
	}
	return true
}

// sumZigzag returns the sum of the unsigned numbers that the stream contains for a residual.
//
// Parameters:
//   - residual: the residual.
var sumZigzag = kernel.New(sumZigzagPlain)

// sumZigzagPlain is the plain version of [sumZigzag].
func sumZigzagPlain(residual []int32) uint64 {
	sum := uint64(0)
	for _, v := range residual {
		sum += uint64(bitio.Zigzag(v))
	}
	return sum
}

// sumDifferences returns the sums of the absolute second differences of the left channel, the right channel, their mean and
// their difference.
//
// Parameters:
//   - left, right: the samples.
var sumDifferences = kernel.New(sumDifferencesPlain)

// sumDifferencesPlain is the plain version of [sumDifferences].
func sumDifferencesPlain(left, right []int32) (sums [4]uint64) {
	right = right[:len(left)]
	for i := 2; i < len(left); i++ {
		l := left[i] - 2*left[i-1] + left[i-2]
		r := right[i] - 2*right[i-1] + right[i-2]
		mean, side := (l+r)>>1, l-r
		sums[0] += uint64(max(l, -l))
		sums[1] += uint64(max(r, -r))
		sums[2] += uint64(max(mean, -mean))
		sums[3] += uint64(max(side, -side))
	}
	return sums
}
