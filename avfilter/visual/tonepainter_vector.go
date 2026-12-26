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

//go:build goexperiment.simd && (amd64 || arm64)

package visual

import (
	_ "simd/archsimd" // The compiler can then inline the methods of the vectors.

	"github.com/avsuite-go/ffmpeg/internal/pixels"
	"github.com/avsuite-go/ffmpeg/internal/vec"
)

func init() {
	mixRow.Add(vec.NameAVX2, mixRowAVX2, vec.HasAVX2())
	barRow.Add(vec.NameAVX2, barRowAVX2, vec.HasAVX2())
}

// mixRowAVX2 is [mixRowPlain] with vectors.
//
// Parameters: refer to mixRowPlain.
func mixRowAVX2(dst []byte, colors, factors, offsets []float32) {
	// Refer to the function nearest.
	round, low := vec.BroadcastFloat32x8(3<<22), vec.BroadcastInt32x8(255)
	mix := func(i int) vec.Uint16x8 {
		sum := vec.LoadFloat32x8(colors[i:]).Mul(vec.LoadFloat32x8(factors[i:])).Add(vec.LoadFloat32x8(offsets[i:]))
		v := sum.Add(round).ToBits().BitsToInt32().And(low)
		return v.GetLo().SaturateToUint16Concat(v.GetHi())
	}
	i := 0
	for ; i+16 <= len(dst); i += 16 {
		pixels.ToBytes(vec.Uint16x16{}.SetLo(mix(i)).SetHi(mix(i + 8))).Store(dst[i:])
	}
	vec.ClearUpperHalves()
	mixRowPlain(dst[i:], colors[i:], factors[i:], offsets[i:])
}

// barRowAVX2 is [barRowPlain] with vectors.
//
// Parameters: refer to barRowPlain.
func barRowAVX2(dst, heights, inverses []float32, low, limit float32) {
	bottom, end, scale := vec.BroadcastFloat32x8(low), vec.BroadcastFloat32x8(limit), vec.BroadcastFloat32x8(1/limit)
	one := vec.BroadcastFloat32x8(1)
	i := 0
	for ; i+8 <= len(dst); i += 8 {
		height := vec.LoadFloat32x8(heights[i:])
		factor := height.Sub(bottom).Mul(vec.LoadFloat32x8(inverses[i:]))
		factor.Mul(scale).IfElse(factor.Less(end), one).Masked(height.Greater(bottom)).Store(dst[i:])
	}
	vec.ClearUpperHalves()
	barRowPlain(dst[i:], heights[i:], inverses[i:], low, limit)
}
