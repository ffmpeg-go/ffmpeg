// audio conversion
// Copyright (c) 2006 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libswresample/audioconvert.c in FFmpeg 9.1.

//go:build goexperiment.simd

package swresample

import (
	"simd/archsimd"

	"github.com/avsuite-go/ffmpeg/avutil"
)

// The functions in this file change the size of the samples. The portable vector package cannot do that, so
// they use the package for AMD64.

func init() {
	supported := archsimd.X86.AVX2()
	conversions[formatPair{avutil.SampleS32, avutil.SampleS16}].Add("avx2", int16ToInt32AVX2, supported)
	conversions[formatPair{avutil.SampleS16, avutil.SampleS32}].Add("avx2", int32ToInt16AVX2, supported)
	conversions[formatPair{avutil.SampleFloat, avutil.SampleS16}].Add("avx2", int16ToFloatAVX2, supported)
	conversions[formatPair{avutil.SampleS16, avutil.SampleFloat}].Add("avx2", floatToInt16AVX2, supported)
}

// int16ToFloatAVX2 is [integerToFloat] with vectors.
//
// Parameters: refer to [conversion].
func int16ToFloatAVX2(dst, src []byte, dstStep, srcStep int) {
	if dstStep == 1 && srcStep == 1 {
		scale := archsimd.BroadcastFloat32x8(1.0 / (1 << 15))
		out, in := avutil.View[float32](dst), avutil.View[int16](src)
		for len(in) >= 8 && len(out) >= 8 {
			archsimd.LoadInt16x8(in).ExtendToInt32().ConvertToFloat32().Mul(scale).Store(out)
			in, out = in[8:], out[8:]
		}
		done := len(src)/2 - len(in)
		dst, src = dst[4*done:], src[2*done:]
		archsimd.ClearAVXUpperBits()
	}
	integerToFloat[float32, int16](dst, src, dstStep, srcStep)
}

// floatToInt16AVX2 is [floatToInteger] with vectors.
//
// Parameters: refer to [conversion].
func floatToInt16AVX2(dst, src []byte, dstStep, srcStep int) {
	if dstStep == 1 && srcStep == 1 {
		scale := archsimd.BroadcastFloat32x8(1 << 15)
		low, high := archsimd.BroadcastFloat32x8(-(1 << 15)), archsimd.BroadcastFloat32x8(1<<15-1)
		out, in := avutil.View[int16](dst), avutil.View[float32](src)
		for len(in) >= 8 && len(out) >= 8 {
			// The operation Max gives its second value if one value is not a number.
			v := archsimd.LoadFloat32x8(in).Mul(scale).Max(low).Min(high).Round().ConvertToInt32()
			v.GetLo().SaturateToInt16Concat(v.GetHi()).Store(out)
			in, out = in[8:], out[8:]
		}
		done := len(src)/4 - len(in)
		dst, src = dst[2*done:], src[4*done:]
		archsimd.ClearAVXUpperBits()
	}
	floatToInteger[int16, float32](dst, src, dstStep, srcStep)
}

// int16ToInt32AVX2 is [integerToInteger] with vectors.
//
// Parameters: refer to [conversion].
func int16ToInt32AVX2(dst, src []byte, dstStep, srcStep int) {
	if dstStep == 1 && srcStep == 1 {
		out, in := avutil.View[int32](dst), avutil.View[int16](src)
		for len(in) >= 8 && len(out) >= 8 {
			archsimd.LoadInt16x8(in).ExtendToInt32().ShiftAllLeft(16).Store(out)
			in, out = in[8:], out[8:]
		}
		done := len(src)/2 - len(in)
		dst, src = dst[4*done:], src[2*done:]
		archsimd.ClearAVXUpperBits()
	}
	integerToInteger[int32, int16](dst, src, dstStep, srcStep)
}

// int32ToInt16AVX2 is [integerToInteger] with vectors.
//
// Parameters: refer to [conversion].
func int32ToInt16AVX2(dst, src []byte, dstStep, srcStep int) {
	if dstStep == 1 && srcStep == 1 {
		out, in := avutil.View[int16](dst), avutil.View[int32](src)
		for len(in) >= 8 && len(out) >= 8 {
			// After the shift, all samples are in the 16-bit range.
			v := archsimd.LoadInt32x8(in).ShiftAllRight(16)
			v.GetLo().SaturateToInt16Concat(v.GetHi()).Store(out)
			in, out = in[8:], out[8:]
		}
		done := len(src)/4 - len(in)
		dst, src = dst[2*done:], src[4*done:]
		archsimd.ClearAVXUpperBits()
	}
	integerToInteger[int16, int32](dst, src, dstStep, srcStep)
}
