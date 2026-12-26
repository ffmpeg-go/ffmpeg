// filters that select frames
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

// Ported to Go from libavfilter/x86/scene_sad.asm in FFmpeg 9.1.

//go:build goexperiment.simd

package flow

import "simd/archsimd"

func init() { sumByteDifferences.Add("avx2", sumDifferencesAVX2, archsimd.X86.AVX2()) }

// sumDifferencesAVX2 is [sumDifferences] with vectors.
//
// Parameters: refer to sumDifferences.
func sumDifferencesAVX2(a, b []uint8) uint64 {
	sum := archsimd.BroadcastUint64x4(0)
	for len(a) >= 32 && len(b) >= 32 {
		sum = sum.Add(archsimd.LoadUint8x32(a).SumOf8AbsDiff(archsimd.LoadUint8x32(b)))
		a, b = a[32:], b[32:]
	}
	half := sum.GetLo().Add(sum.GetHi())
	total := half.GetElem(0) + half.GetElem(1)
	archsimd.ClearAVXUpperBits()
	return total + sumDifferences(a, b)
}
