//go:build goexperiment.simd && (amd64 || arm64)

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

import (
	_ "simd/archsimd" // The compiler can then inline the methods of the vectors.

	"github.com/avsuite-go/ffmpeg/internal/vec"
)

func init() { uncouple.Add(vec.NameAVX2, uncoupleAVX2, vec.HasAVX2()) }

// uncoupleAVX2 is the AVX2 version of [uncouple].
//
// Parameters: refer to uncouplePlain.
func uncoupleAVX2(magnitudes, angles []float32) {
	zero, sign := vec.Float32x8{}, vec.BroadcastInt32x8(-1<<31)
	i := 0
	for ; i+8 <= len(magnitudes); i += 8 {
		magnitude, angle := vec.LoadFloat32x8(magnitudes[i:]), vec.LoadFloat32x8(angles[i:])
		change := angle.IfElse(magnitude.Greater(zero), angle.AsInt32x8().Xor(sign).AsFloat32x8())
		isPositive := angle.Greater(zero)
		magnitude.IfElse(isPositive, magnitude.Add(change)).Store(magnitudes[i:])
		magnitude.Sub(change).IfElse(isPositive, magnitude).Store(angles[i:])
	}
	vec.ClearUpperHalves()
	uncouplePlain(magnitudes[i:], angles[i:])
}
