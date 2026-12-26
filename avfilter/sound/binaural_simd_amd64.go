// the fast version of the sums in the filter headphone
// Copyright (c) 2013-2015 Andreas Fuchs, Wolfgang Hrauda
// Copyright (c) 2017 Paul B Mahol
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

// Ported to Go from libavfilter/af_headphone.c in FFmpeg 9.1.

//go:build goexperiment.simd

package sound

import "simd/archsimd"

func init() { addSlidingSums.Add("avx2", addSlidingSumsAVX2, archsimd.X86.AVX2()) }

// addSlidingSumsAVX2 is a version of [addSlidingSumsPlain]. It calculates 32 sums at the same time. Thus the order of the additions in
// each sum is the same as in the plain version.
//
// Parameters: refer to addSlidingSumsPlain.
func addSlidingSumsAVX2(out, factors, samples []float32) {
	i := 0
	for ; i+32 <= len(out); i += 32 {
		var a, b, c, d archsimd.Float32x8
		x := samples[i:][:len(factors)+31]
		for j, v := range factors {
			factor, y := archsimd.BroadcastFloat32x8(v), x[j:][:32]
			a = a.Add(archsimd.LoadFloat32x8(y).Mul(factor))
			b = b.Add(archsimd.LoadFloat32x8(y[8:]).Mul(factor))
			c = c.Add(archsimd.LoadFloat32x8(y[16:]).Mul(factor))
			d = d.Add(archsimd.LoadFloat32x8(y[24:]).Mul(factor))
		}
		y := out[i:][:32]
		a.Add(archsimd.LoadFloat32x8(y)).Store(y)
		b.Add(archsimd.LoadFloat32x8(y[8:])).Store(y[8:])
		c.Add(archsimd.LoadFloat32x8(y[16:])).Store(y[16:])
		d.Add(archsimd.LoadFloat32x8(y[24:])).Store(y[24:])
	}
	archsimd.ClearAVXUpperBits()
	addSlidingSumsPlain(out[i:], factors, samples[i:])
}
