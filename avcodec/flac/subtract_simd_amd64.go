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

//go:build goexperiment.simd

package flac

import (
	"math"
	"simd/archsimd"
)

func init() {
	supported := archsimd.X86.AVX2()
	subtract16.Add("avx2", subtract16AVX2, supported)
	subtract32.Add("avx2", subtract32AVX2, supported)
}

// subtract16AVX2 is the same as [subtract16Vector], but it has the shift in a vector. The portable function for a shift
// that is not constant moves the number to a vector with an SSE instruction in each step. After AVX instructions, that
// makes the function 6 times slower.
//
// Parameters: refer to [subtract].
func subtract16AVX2(dst, src, filter []int32, shift int) {
	const width = 8
	order := len(filter)
	copy(dst, src[:order])
	shifts := archsimd.BroadcastUint32x8(uint32(shift))
	i := order
	for ; i+2*width <= len(src); i += 2 * width {
		past := src[i-order:][:order+2*width]
		var first, second archsimd.Int32x8
		for j, c := range filter {
			f := archsimd.BroadcastInt32x8(c)
			p := past[order-1-j:]
			first = first.Add(archsimd.LoadInt32x8(p).Mul(f))
			second = second.Add(archsimd.LoadInt32x8(p[width:]).Mul(f))
		}
		now := past[order:]
		archsimd.LoadInt32x8(now).Sub(first.ShiftRight(shifts)).Store(dst[i:])
		archsimd.LoadInt32x8(now[width:]).Sub(second.ShiftRight(shifts)).Store(dst[i+width:])
	}
	archsimd.ClearAVXUpperBits()
	subtract16Rest(dst, src, filter, shift, i)
}

// subtract32AVX2 calculates the sums of four samples at the same time. The sums have a maximum of 51 bits (32 for a sample,
// 15 for a coefficient and 5 for the number of coefficients, without the second sign), thus a float64 number contains each
// sum without an error.
//
// Parameters: refer to [subtract].
func subtract32AVX2(dst, src, filter []int32, shift int) {
	const width = 4
	order := len(filter)
	copy(dst, src[:order])
	var factors [32]float64
	for i, c := range filter {
		factors[i] = float64(c)
	}
	scale := archsimd.BroadcastFloat64x4(1 / float64(uint64(1)<<shift))
	lowest, highest := archsimd.BroadcastFloat64x4(math.MinInt32), archsimd.BroadcastFloat64x4(math.MaxInt32)
	i := order
	for ; i+width <= len(src); i += width {
		past := src[i-order:][:order+width]
		var sum archsimd.Float64x4
		for j, c := range factors[:order] {
			v := archsimd.LoadInt32x4(past[order-1-j:]).ConvertToFloat64()
			sum = sum.Add(v.Mul(archsimd.BroadcastFloat64x4(c)))
		}
		prediction := sum.Mul(scale).Floor().Max(lowest).Min(highest).ConvertToInt32()
		archsimd.LoadInt32x4(past[order:]).Sub(prediction).Store(dst[i:])
	}
	archsimd.ClearAVXUpperBits()
	for ; i < len(src); i++ {
		sum := predictSample(src, filter, i) >> shift
		dst[i] = src[i] - int32(min(max(sum, math.MinInt32), math.MaxInt32))
	}
}
