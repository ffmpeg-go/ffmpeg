// additions for the filters that blur a picture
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

//go:build goexperiment.simd

package picture

import "simd/archsimd"

func init() { addWords.Add("avx2", addWordsAVX2, archsimd.X86.AVX2()) }

// addWordsAVX2 is [addWordsPlain] with vectors.
//
// Parameters: refer to addWordsPlain.
func addWordsAVX2(dst, a, b []uint32) {
	for len(dst) >= 8 && len(a) >= 8 && len(b) >= 8 {
		archsimd.LoadUint32x8(a).Add(archsimd.LoadUint32x8(b)).Store(dst)
		dst, a, b = dst[8:], a[8:], b[8:]
	}
	archsimd.ClearAVXUpperBits()
	addWordsPlain(dst, a, b)
}
