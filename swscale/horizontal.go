// horizontal scaling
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

// Ported to Go from libswscale/swscale.c and libswscale/hscale_fast_bilinear.c in FFmpeg 9.1.

package swscale

import (
	"math"

	"github.com/avsuite-go/ffmpeg/internal/kernel"
)

// line is the type of the samples between the horizontal and the vertical scaling. The samples of int16 have
// 15 bits, and the samples of int32 have 19 bits.
type line interface{ int16 | int32 }

// lineLimit returns the largest sample of a type.
func lineLimit[T line]() int32 {
	if isWide[T]() {
		return 1<<19 - 1
	}
	return 1<<15 - 1
}

// isWide tells if the samples have 19 bits.
func isWide[T line]() bool {
	var zero T
	_, wide := any(zero).(int32)
	return wide
}

// scaleLine changes the width of a row.
//
// Parameters:
//   - dst: the output.
//   - src: the input.
//   - bank: the filters.
//   - shift: the shift to the right that gives the output the correct number of bits.
func scaleLine[S sample, T line](dst []T, src []S, bank *filterBank, shift int) {
	limit := lineLimit[T]()
	size := bank.size
	coefficients := bank.coefficients
	if size == 1 { // The width stays the same, or the filter selects the nearest sample.
		positions := bank.positions[:len(dst)]
		coefficients = coefficients[:len(dst)]
		for i := range dst {
			dst[i] = T(min(int32(src[positions[i]])*int32(coefficients[i])>>shift, limit))
		}
		return
	}
	for i := range dst {
		first := int(bank.positions[i])
		filter := coefficients[i*size : (i+1)*size]
		in := src[first : first+size]
		in = in[:len(filter)]
		sum := int32(0)
		for j, c := range filter {
			sum += int32(in[j]) * int32(c)
		}
		dst[i] = T(min(sum>>shift, limit))
	}
}

// scaleBytes and scaleWords are the versions of [scaleLine] for the most frequent types.
var (
	scaleBytes = kernel.New(scaleLine[uint8, int16])
	scaleWords = kernel.New(scaleLine[uint16, int16])
)

// lineScaler returns the best version of [scaleLine] for the types.
func lineScaler[S sample, T line]() func(dst []T, src []S, bank *filterBank, shift int) {
	for _, best := range []any{scaleBytes.Best, scaleWords.Best} {
		if f, ok := best.(func([]T, []S, *filterBank, int)); ok {
			return f
		}
	}
	return scaleLine[S, T]
}

// lineShift returns the shift for [scaleLine].
//
// Parameters:
//   - f: the input format.
//   - bits: the number of bits in a sample of the input.
//   - wide: true if the output has 19 bits.
func lineShift(f format, bits int, wide bool) int {
	shift := bits - 1
	switch {
	case bits == 8:
		shift = 7
	case (f.isAnyRGB() || f.isPalette()) && f.depth() < 16:
		shift = 13
	case f.isFloat():
		shift = 15
	}
	if wide {
		shift -= 4
	}
	return shift
}

// fastLuma changes the width of a row of luma with the fast bilinear algorithm.
//
// Parameters:
//   - dst: the output.
//   - src: the input.
//   - step: the distance in the input for one output sample, multiplied by 65536.
func fastLuma[S sample, T line](dst []T, src []S, step int) {
	last := len(src) - 1
	for i := range dst {
		x := i * step
		if x>>16 >= last {
			dst[i] = T(int32(src[last]) << 7)
			continue
		}
		a, b := int32(src[x>>16]), int32(src[x>>16+1])
		dst[i] = T(a<<7 + (b-a)*int32(x&0xFFFF>>9))
	}
}

// fastChroma changes the width of a row of chroma with the fast bilinear algorithm.
//
// Parameters: refer to [fastLuma].
func fastChroma[S sample, T line](dst []T, src []S, step int) {
	last := len(src) - 1
	for i := range dst {
		x := i * step
		if x>>16 >= last {
			dst[i] = T(int32(src[last]) << 7)
			continue
		}
		weight := int32(x & 0xFFFF >> 9)
		dst[i] = T(int32(src[x>>16])*(weight^127) + int32(src[x>>16+1])*weight)
	}
}

// rangeChange changes samples from the limited to the full range, or the opposite.
type rangeChange struct {
	scale, offset int64
	shift         int
	clip          bool // The result can be larger than the largest sample.
}

// applyRange changes the samples of a row.
//
// Parameters:
//   - r: the change. If it is nil, the function does nothing.
//   - samples: the row.
func applyRange[T line](r *rangeChange, samples []T) {
	if r == nil {
		return
	}
	limit := int32(math.MaxInt32)
	if r.clip {
		limit = lineLimit[T]()
	}
	if isWide[T]() {
		for i, v := range samples {
			samples[i] = T(min(int32((int64(v)*r.scale+r.offset)>>r.shift), limit))
		}
		return
	}
	scale, offset := int32(uint16(r.scale)), int32(r.offset)
	for i, v := range samples {
		samples[i] = T(min((int32(v)*scale+offset)>>r.shift, limit))
	}
}

// newRangeChange calculates the change for luma or chroma.
//
// Parameters:
//   - full: true if the output has the full range.
//   - top: the largest value of the limited range for samples of 8 bits.
//   - depth: the number of bits in an output sample.
func newRangeChange(full bool, top int64, depth int) *rangeChange {
	depth = min(depth, 16)
	shift, lineBits := 14, 15
	if depth > 14 {
		shift, lineBits = 18, 19
	}
	type limits struct{ low, high int64 }
	src, dst := limits{0, 1<<depth - 1}, limits{16 << (depth - 8), top << (depth - 8)}
	if full {
		src, dst = dst, src
	}
	extra := lineBits - depth
	total := shift + extra
	scale := ceilShift(((dst.high-dst.low)<<total)/(src.high-src.low), extra)
	return &rangeChange{scale, dst.high<<total - src.high<<extra*scale + 1<<(shift-1), shift, full}
}

// ceilShift divides by a power of two. It rounds the result up.
//
// Parameters:
//   - v: the value.
//   - shift: the base-2 logarithm of the divisor.
func ceilShift[T int | int64](v T, shift int) T { return -(-v >> shift) }
