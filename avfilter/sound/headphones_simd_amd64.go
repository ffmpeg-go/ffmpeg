// filter earwax, with vectors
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

// Ported to Go from libavfilter/af_earwax.c in FFmpeg 9.1.

//go:build goexperiment.simd

package sound

import "simd/archsimd"

func init() { earwaxRow.Add("avx2", earwaxRowAVX2, archsimd.X86.AVX2()) }

// earwaxRowAVX2 is a version of [earwaxRowPlain].
//
// Parameters: refer to earwaxRowPlain.
func earwaxRowAVX2(out, near, far []int16) {
	nearFirst, nearLast := archsimd.LoadInt16x16(earwaxNear[:]), archsimd.LoadInt16x16(earwaxNear[16:])
	farFirst, farLast := archsimd.LoadInt16x16(earwaxFar[:]), archsimd.LoadInt16x16(earwaxFar[16:])
	for i := range out {
		a, b := near[i:][:earwaxSize], far[i:][:earwaxSize]
		first := archsimd.LoadInt16x16(a).DotProductPairs(nearFirst).Add(archsimd.LoadInt16x16(a[16:]).DotProductPairs(nearLast))
		second := archsimd.LoadInt16x16(b).DotProductPairs(farFirst).Add(archsimd.LoadInt16x16(b[16:]).DotProductPairs(farLast))
		// Add the 8 numbers of each vector.
		half := first.GetLo().Add(first.GetHi()).ConcatAddPairs(second.GetLo().Add(second.GetHi()))
		half = half.ConcatAddPairs(half)
		out[i] = int16(saturate16(saturate16(half.GetElem(0)>>7) + saturate16(half.GetElem(1)>>7)))
	}
	archsimd.ClearAVXUpperBits()
}
