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

package opus

import "simd/archsimd"

func init() { filterPitch.Add("avx2", filterPitchAVX2, archsimd.X86.AVX2()) }

// filterPitchAVX2 is the AVX2 version of [filterPitch]. The period is larger than the size of a vector. Thus a vector never
// needs a sample that it changes.
//
// Parameters: refer to [filterPitch].
func filterPitchAVX2(x []float32, history int, gains *[3]float32) {
	g0, g1 := archsimd.BroadcastFloat32x8(gains[0]), archsimd.BroadcastFloat32x8(gains[1])
	g2 := archsimd.BroadcastFloat32x8(gains[2])
	i := 0
	for ; i+history+8 <= len(x); i += 8 {
		p := x[i:][:12]
		inner := archsimd.LoadFloat32x8(p[1:]).Add(archsimd.LoadFloat32x8(p[3:]))
		outer := archsimd.LoadFloat32x8(p[4:]).Add(archsimd.LoadFloat32x8(p))
		sum := archsimd.LoadFloat32x8(p[2:]).Mul(g0).Add(inner.Mul(g1)).Add(outer.Mul(g2))
		archsimd.LoadFloat32x8(x[i+history:]).Add(sum).Store(x[i+history:])
	}
	archsimd.ClearAVXUpperBits()
	filterPitchPlain(x[i:], history, gains)
}
