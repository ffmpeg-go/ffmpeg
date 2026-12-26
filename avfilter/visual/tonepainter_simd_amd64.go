// vector functions for the pictures of the filter showcqt
// Copyright (c) 2014-2015 Muhammad Faiz <mfcc64@gmail.com>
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

// Ported to Go from libavfilter/avf_showcqt.c in FFmpeg 9.1.

//go:build goexperiment.simd

package visual

import (
	"simd/archsimd"

	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	mixRow.Add("avx2", mixRowAVX2, archsimd.X86.AVX2())
	barRow.Add("avx2", barRowAVX2, archsimd.X86.AVX2())
}

// mixRowAVX2 is [mixRowPlain] with vectors.
//
// Parameters: refer to mixRowPlain.
func mixRowAVX2(dst []byte, colors, factors, offsets []float32) {
	// Refer to the function nearest.
	round, low := archsimd.BroadcastFloat32x8(3<<22), archsimd.BroadcastInt32x8(255)
	mix := func(i int) archsimd.Uint16x8 {
		sum := archsimd.LoadFloat32x8(colors[i:]).Mul(archsimd.LoadFloat32x8(factors[i:])).Add(archsimd.LoadFloat32x8(offsets[i:]))
		v := sum.Add(round).ToBits().BitsToInt32().And(low)
		return v.GetLo().SaturateToUint16Concat(v.GetHi())
	}
	i := 0
	for ; i+16 <= len(dst); i += 16 {
		pixels.ToBytes(archsimd.Uint16x16{}.SetLo(mix(i)).SetHi(mix(i + 8))).Store(dst[i:])
	}
	archsimd.ClearAVXUpperBits()
	mixRowPlain(dst[i:], colors[i:], factors[i:], offsets[i:])
}

// barRowAVX2 is [barRowPlain] with vectors.
//
// Parameters: refer to barRowPlain.
func barRowAVX2(dst, heights, inverses []float32, low, limit float32) {
	bottom, end, scale := archsimd.BroadcastFloat32x8(low), archsimd.BroadcastFloat32x8(limit), archsimd.BroadcastFloat32x8(1/limit)
	one := archsimd.BroadcastFloat32x8(1)
	i := 0
	for ; i+8 <= len(dst); i += 8 {
		height := archsimd.LoadFloat32x8(heights[i:])
		factor := height.Sub(bottom).Mul(archsimd.LoadFloat32x8(inverses[i:]))
		factor.Mul(scale).Merge(one, factor.Less(end)).Masked(height.Greater(bottom)).Store(dst[i:])
	}
	archsimd.ClearAVXUpperBits()
	barRowPlain(dst[i:], heights[i:], inverses[i:], low, limit)
}
