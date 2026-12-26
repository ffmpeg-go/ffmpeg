//go:build goexperiment.simd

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

package vorbis

import "simd/archsimd"

func init() { uncouple.Add("avx2", uncoupleAVX2, archsimd.X86.AVX2()) }

// uncoupleAVX2 is the AVX2 version of [uncouple].
//
// Parameters: refer to uncouplePlain.
func uncoupleAVX2(magnitudes, angles []float32) {
	zero, sign := archsimd.Float32x8{}, archsimd.BroadcastInt32x8(-1<<31)
	i := 0
	for ; i+8 <= len(magnitudes); i += 8 {
		magnitude, angle := archsimd.LoadFloat32x8(magnitudes[i:]), archsimd.LoadFloat32x8(angles[i:])
		change := angle.IfElse(magnitude.Greater(zero), angle.AsInt32x8().Xor(sign).AsFloat32x8())
		isPositive := angle.Greater(zero)
		magnitude.IfElse(isPositive, magnitude.Add(change)).Store(magnitudes[i:])
		magnitude.Sub(change).IfElse(isPositive, magnitude).Store(angles[i:])
	}
	archsimd.ClearAVXUpperBits()
	uncouplePlain(magnitudes[i:], angles[i:])
}
