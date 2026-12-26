// vector products of samples and filters for AMD64
// Copyright (c) 2012 Michael Niedermayer
// Copyright (c) 2014 James Almer <jamrial@gmail.com>
// Copyright (c) 2014 Ronald S. Bultje <rsbultje@gmail.com>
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

// Ported to Go from libswresample/x86/resample.asm in FFmpeg 9.1.

//go:build goexperiment.simd && (amd64 || arm64)

package swresample

import (
	"math"
	_ "simd/archsimd" // The compiler can then inline the methods of the vectors.

	"github.com/avsuite-go/ffmpeg/internal/vec"
)

// The floating-point functions in this file do the operations in the same order as the FMA3 assembly code of
// FFmpeg. Thus their last bits agree with FFmpeg on a usual computer, but not with the plain functions, which
// agree with the C code. The integer functions agree with both.

func init() {
	fused := vec.HasAVX2() && vec.HasFMA()
	int16Arithmetic.products.Add(vec.NameAVX2, products[int16]{commonInt16AVX2, linearInt16AVX2}, vec.HasAVX2())
	float32Arithmetic.products.Add(vec.NameFMA, products[float32]{commonFloat32FMA3, linearFloat32FMA3}, fused)
	float64Arithmetic.products.Add(vec.NameFMA, products[float64]{commonFloat64FMA3, linearFloat64FMA3}, fused)
}

// commonFloat32FMA3 is the function common of [products].
func commonFloat32FMA3(src, filter []float32) float32 {
	return addLanesFloat32(sumFloat32FMA3(src, filter))
}

// linearFloat32FMA3 is the function linear of [products].
func linearFloat32FMA3(src, filter, next []float32, fraction, unit int) float32 {
	// Scalar operations are slow after the vector operations, so this one is first.
	position := float32(fraction) * (1 / float32(unit))
	a, b := sumFloat32FMA3(src, filter), sumFloat32FMA3(src, next)
	return addLanesFloat32(b.Sub(a).MulAdd(vec.BroadcastFloat32x4(position), a))
}

// sumFloat32FMA3 returns four parts of the sum of all products.
//
// Parameters:
//   - src: the samples.
//   - filter: the coefficients.
func sumFloat32FMA3(src, filter []float32) vec.Float32x4 {
	var sum vec.Float32x8
	for len(src) >= 8 && len(filter) >= 8 {
		sum = vec.LoadFloat32x8(src).MulAdd(vec.LoadFloat32x8(filter), sum)
		src, filter = src[8:], filter[8:]
	}
	if len(src) > 0 {
		last, _ := vec.LoadFloat32x8Part(src)
		sum = last.MulAdd(vec.LoadFloat32x8(filter), sum)
	}
	return sum.GetLo().Add(sum.GetHi())
}

// addLanesFloat32 returns the sum of the elements of v.
func addLanesFloat32(v vec.Float32x4) float32 {
	var lanes [4]float32
	v.StoreArray(&lanes)
	vec.ClearUpperHalves()
	return (lanes[0] + lanes[2]) + (lanes[1] + lanes[3])
}

// commonFloat64FMA3 is the function common of [products].
func commonFloat64FMA3(src, filter []float64) float64 {
	return addLanesFloat64(sumFloat64FMA3(src, filter))
}

// linearFloat64FMA3 is the function linear of [products].
func linearFloat64FMA3(src, filter, next []float64, fraction, unit int) float64 {
	// Scalar operations are slow after the vector operations, so this one is first.
	position := float64(fraction) * (1 / float64(unit))
	a, b := sumFloat64FMA3(src, filter), sumFloat64FMA3(src, next)
	return addLanesFloat64(b.Sub(a).MulAdd(vec.BroadcastFloat64x2(position), a))
}

// sumFloat64FMA3 returns two parts of the sum of all products.
//
// Parameters:
//   - src: the samples.
//   - filter: the coefficients.
func sumFloat64FMA3(src, filter []float64) vec.Float64x2 {
	var sum vec.Float64x4
	for len(src) >= 4 && len(filter) >= 4 {
		sum = vec.LoadFloat64x4(src).MulAdd(vec.LoadFloat64x4(filter), sum)
		src, filter = src[4:], filter[4:]
	}
	if len(src) > 0 {
		last, _ := vec.LoadFloat64x4Part(src)
		sum = last.MulAdd(vec.LoadFloat64x4(filter), sum)
	}
	return sum.GetLo().Add(sum.GetHi())
}

// addLanesFloat64 returns the sum of the elements of v.
func addLanesFloat64(v vec.Float64x2) float64 {
	var lanes [2]float64
	v.StoreArray(&lanes)
	vec.ClearUpperHalves()
	return lanes[0] + lanes[1]
}

// commonInt16AVX2 is [commonInt16] with vectors.
func commonInt16AVX2(src, filter []int16) int16 {
	// One lane has only some of the coefficients. Their sum is too small for an overflow.
	sum := int64(1 << 14)
	for _, v := range sumInt16AVX2(src, filter) {
		sum += int64(v)
	}
	return int16(min(max(sum>>15, math.MinInt16), math.MaxInt16))
}

// linearInt16AVX2 is [linearInt16] with vectors.
func linearInt16AVX2(src, filter, next []int16, fraction, unit int) int16 {
	a, b := int32(1<<14), int32(1<<14)
	for _, v := range sumInt16AVX2(src, filter) {
		a += v
	}
	for _, v := range sumInt16AVX2(src, next) {
		b += v
	}
	return interpolateInt16(a, b, fraction, unit)
}

// sumInt16AVX2 returns four parts of the sum of all products.
//
// Parameters:
//   - src: the samples.
//   - filter: the coefficients.
func sumInt16AVX2(src, filter []int16) (lanes [4]int32) {
	var sum vec.Int32x8
	for len(src) >= 16 && len(filter) >= 16 {
		sum = sum.Add(vec.LoadInt16x16(src).DotProductPairs(vec.LoadInt16x16(filter)))
		src, filter = src[16:], filter[16:]
	}
	if len(src) > 0 {
		samples, _ := vec.LoadInt16x16Part(src)
		coefficients, _ := vec.LoadInt16x16Part(filter)
		sum = sum.Add(samples.DotProductPairs(coefficients))
	}
	sum.GetLo().Add(sum.GetHi()).StoreArray(&lanes)
	vec.ClearUpperHalves()
	return lanes
}
