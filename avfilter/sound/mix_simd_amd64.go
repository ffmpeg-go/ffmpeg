// Filter that mixes audio streams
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

// Ported to Go from libavutil/x86/float_dsp.asm in FFmpeg 9.1.

//go:build goexperiment.simd

package sound

import "simd/archsimd"

func init() {
	fused := archsimd.X86.AVX2() && archsimd.X86.FMA()
	accumulateFloat32.Add("fma3", accumulateFloat32FMA3, fused)
	accumulateFloat64.Add("fma3", accumulateFloat64FMA3, fused)
}

// accumulateFloat32FMA3 is [accumulate] with vectors.
//
// Parameters: refer to accumulate.
func accumulateFloat32FMA3(dst, src []float32, factor float32) {
	f := archsimd.BroadcastFloat32x8(factor)
	for len(src) >= 8 && len(dst) >= 8 {
		archsimd.LoadFloat32x8(src).MulAdd(f, archsimd.LoadFloat32x8(dst)).Store(dst)
		dst, src = dst[8:], src[8:]
	}
	if len(src) > 0 {
		s, _ := archsimd.LoadFloat32x8Part(src)
		d, _ := archsimd.LoadFloat32x8Part(dst)
		s.MulAdd(f, d).StorePart(dst)
	}
	archsimd.ClearAVXUpperBits()
}

// accumulateFloat64FMA3 is [accumulate] with vectors.
//
// Parameters: refer to accumulate.
func accumulateFloat64FMA3(dst, src []float64, factor float64) {
	f := archsimd.BroadcastFloat64x4(factor)
	for len(src) >= 4 && len(dst) >= 4 {
		archsimd.LoadFloat64x4(src).MulAdd(f, archsimd.LoadFloat64x4(dst)).Store(dst)
		dst, src = dst[4:], src[4:]
	}
	if len(src) > 0 {
		s, _ := archsimd.LoadFloat64x4Part(src)
		d, _ := archsimd.LoadFloat64x4Part(dst)
		s.MulAdd(f, d).StorePart(dst)
	}
	archsimd.ClearAVXUpperBits()
}
