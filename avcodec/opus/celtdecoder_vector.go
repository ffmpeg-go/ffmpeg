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

package opus

import (
	_ "simd/archsimd" // The compiler can then inline the methods of the vectors.

	"github.com/avsuite-go/ffmpeg/internal/vec"
)

func init() { filterPitch.Add(vec.NameAVX2, filterPitchAVX2, vec.HasAVX2()) }

// filterPitchAVX2 is the AVX2 version of [filterPitch]. The period is larger than the size of a vector. Thus a vector never
// needs a sample that it changes.
//
// Parameters: refer to [filterPitch].
func filterPitchAVX2(x []float32, history int, gains *[3]float32) {
	g0, g1 := vec.BroadcastFloat32x8(gains[0]), vec.BroadcastFloat32x8(gains[1])
	g2 := vec.BroadcastFloat32x8(gains[2])
	i := 0
	for ; i+history+8 <= len(x); i += 8 {
		p := x[i:][:12]
		inner := vec.LoadFloat32x8(p[1:]).Add(vec.LoadFloat32x8(p[3:]))
		outer := vec.LoadFloat32x8(p[4:]).Add(vec.LoadFloat32x8(p))
		sum := vec.LoadFloat32x8(p[2:]).Mul(g0).Add(inner.Mul(g1)).Add(outer.Mul(g2))
		vec.LoadFloat32x8(x[i+history:]).Add(sum).Store(x[i+history:])
	}
	vec.ClearUpperHalves()
	filterPitchPlain(x[i:], history, gains)
}
