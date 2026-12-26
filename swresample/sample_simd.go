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
	"math"
	"simd"

	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/kernel"
)

func init() {
	hardware := !simd.Emulated()
	conversions[formatPair{avutil.SampleFloat, avutil.SampleS32}].Add("vector", int32ToFloatVector, hardware)
	conversions[formatPair{avutil.SampleS32, avutil.SampleFloat}].Add("vector", floatToInt32Vector, hardware)
}

// int32ToFloatVector is [integerToFloat] with vectors.
//
// Parameters: refer to [conversion].
func int32ToFloatVector(dst, src []byte, dstStep, srcStep int) {
	if dstStep == 1 && srcStep == 1 {
		scale := simd.BroadcastFloat32s(1.0 / (1 << 31))
		width := scale.Len()
		out, in := avutil.View[float32](dst), avutil.View[int32](src)
		for len(in) >= width && len(out) >= width {
			simd.LoadInt32s(in).ConvertToFloat32().Mul(scale).Store(out)
			in, out = in[width:], out[width:]
		}
		kernel.FinishVectors()
		done := len(src)/4 - len(in)
		dst, src = dst[4*done:], src[4*done:]
	}
	integerToFloat[float32, int32](dst, src, dstStep, srcStep)
}

// floatToInt32Vector is [floatToInteger] with vectors.
//
// Parameters: refer to [conversion].
func floatToInt32Vector(dst, src []byte, dstStep, srcStep int) {
	if dstStep == 1 && srcStep == 1 {
		scale := simd.BroadcastFloat32s(1 << 31)
		low := simd.BroadcastFloat32s(-(1 << 31))
		lowest, highest := simd.BroadcastInt32s(math.MinInt32), simd.BroadcastInt32s(math.MaxInt32)
		// The addition of this constant to a small number rounds the number to an integer.
		round := simd.BroadcastFloat32s(1 << 23)
		var zero simd.Float32s
		width := scale.Len()
		out, in := avutil.View[int32](dst), avutil.View[float32](src)
		for len(in) >= width && len(out) >= width {
			v := simd.LoadFloat32s(in).Mul(scale)
			magnitude := v.Abs()
			rounded := magnitude.Add(round).Sub(round)
			rounded = rounded.Neg().IfElse(v.Less(zero), rounded)
			// Numbers of 1<<23 and more are always integers.
			v = rounded.IfElse(magnitude.Less(round), v)
			result := v.ConvertToInt32().IfElse(v.GreaterEqual(low), lowest) // Also for "not a number".
			highest.IfElse(v.GreaterEqual(scale), result).Store(out)
			in, out = in[width:], out[width:]
		}
		kernel.FinishVectors()
		done := len(src)/4 - len(in)
		dst, src = dst[4*done:], src[4*done:]
	}
	floatToInteger[int32, float32](dst, src, dstStep, srcStep)
}
