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

func init() { addSpans.Add("avx2", addSpansAVX2, archsimd.X86.AVX2()) }

// addSpansAVX2 is [addSpansPlain] with vectors.
//
// Parameters: refer to addSpansPlain.
func addSpansAVX2(sums, row []float32) {
	count := len(row) - len(sums) + 1
	for len(sums) >= 8 && len(row) >= count+7 {
		sum := archsimd.LoadFloat32x8(sums)
		for part := row[:count+7]; len(part) >= 8; part = part[1:] {
			sum = sum.Add(archsimd.LoadFloat32x8(part))
		}
		sum.Store(sums)
		sums, row = sums[8:], row[8:]
	}
	archsimd.ClearAVXUpperBits()
	addSpansPlain(sums, row)
}
