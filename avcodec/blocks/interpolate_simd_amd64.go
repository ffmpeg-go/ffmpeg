// Interpolation of blocks, with vectors
// Copyright (C) 2010 David Conrad
// Copyright (C) 2010 Ronald S. Bultje
// Copyright (C) 2014 Peter Ross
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

// Ported to Go from libavcodec/vp8dsp.c in FFmpeg 9.1.

//go:build goexperiment.simd

package blocks

import (
	"simd/archsimd"

	"github.com/ffmpeg-go/ffmpeg/internal/pixels"
)

func init() { Interpolator.Add("avx2", interpolateAVX2, archsimd.X86.AVX2()) }

// The sum of the products can be from -127*255 to 2*127*255, but not with all filters. A bias makes the numbers positive, thus
// they are correct modulo 65536 if the range is less than that.
const (
	interpolateBias  = 1 << 13
	interpolateShift = 7
)

// interpolateAVX2 is [interpolate] with vectors.
//
// Parameters: refer to Interpolate.
func interpolateAVX2(dst, src []byte, dstStride, srcStride, step, width, height int, f *Taps) {
	pixels.PrepareSmallVectors()
	out, in := pixels.NewView(dst, dstStride, width, height), pixels.NewView(src, srcStride, 5*step+width, height)
	hasSix := f[0] != 0 || f[5] != 0
	if width == 16 {
		factor := func(i int) archsimd.Uint16x16 { return archsimd.BroadcastUint16x16(uint16(int16(f[i]))) }
		f0, f1, f2, f3, f4, f5 := factor(0), factor(1), factor(2), factor(3), factor(4), factor(5)
		bias := archsimd.BroadcastUint16x16(interpolateBias + 64)
		for y := range height {
			row := y * srcStride
			sum := in.Load16(row + 2*step).ExtendToUint16().Mul(f2).Add(in.Load16(row + 3*step).ExtendToUint16().Mul(f3)).
				Add(in.Load16(row + step).ExtendToUint16().Mul(f1)).Add(in.Load16(row + 4*step).ExtendToUint16().Mul(f4))
			if hasSix {
				sum = sum.Add(in.Load16(row).ExtendToUint16().Mul(f0)).Add(in.Load16(row + 5*step).ExtendToUint16().Mul(f5))
			}
			v := sum.Add(bias).ShiftAllRight(interpolateShift).SubSaturated(archsimd.BroadcastUint16x16(interpolateBias >> interpolateShift))
			out.Store16(y*dstStride, pixels.ToBytes(v.Min(archsimd.BroadcastUint16x16(255))))
		}
		archsimd.ClearAVXUpperBits()
		return
	}

	// This part is the same with smaller vectors.
	factor := func(i int) archsimd.Uint16x8 { return archsimd.BroadcastUint16x8(uint16(int16(f[i]))) }
	f0, f1, f2, f3, f4, f5 := factor(0), factor(1), factor(2), factor(3), factor(4), factor(5)
	bias := archsimd.BroadcastUint16x8(interpolateBias + 64)
	low := archsimd.LoadInt8x16Array(&pixels.LowBytes)
	if width == 4 {
		for y := range height {
			row := y * srcStride
			sum := in.Load4(row + 2*step).ExtendLo8ToUint16().Mul(f2).Add(in.Load4(row + 3*step).ExtendLo8ToUint16().Mul(f3)).
				Add(in.Load4(row + step).ExtendLo8ToUint16().Mul(f1)).Add(in.Load4(row + 4*step).ExtendLo8ToUint16().Mul(f4))
			if hasSix {
				sum = sum.Add(in.Load4(row).ExtendLo8ToUint16().Mul(f0)).Add(in.Load4(row + 5*step).ExtendLo8ToUint16().Mul(f5))
			}
			v := sum.Add(bias).ShiftAllRight(interpolateShift).SubSaturated(archsimd.BroadcastUint16x8(interpolateBias >> interpolateShift))
			out.Store4(y*dstStride, v.Min(archsimd.BroadcastUint16x8(255)).AsUint8x16().PermuteOrZero(low))
		}
		return
	}
	for y := range height {
		row := y * srcStride
		sum := in.Load8(row + 2*step).ExtendLo8ToUint16().Mul(f2).Add(in.Load8(row + 3*step).ExtendLo8ToUint16().Mul(f3)).
			Add(in.Load8(row + step).ExtendLo8ToUint16().Mul(f1)).Add(in.Load8(row + 4*step).ExtendLo8ToUint16().Mul(f4))
		if hasSix {
			sum = sum.Add(in.Load8(row).ExtendLo8ToUint16().Mul(f0)).Add(in.Load8(row + 5*step).ExtendLo8ToUint16().Mul(f5))
		}
		v := sum.Add(bias).ShiftAllRight(interpolateShift).SubSaturated(archsimd.BroadcastUint16x8(interpolateBias >> interpolateShift))
		out.Store8(y*dstStride, v.Min(archsimd.BroadcastUint16x8(255)).AsUint8x16().PermuteOrZero(low))
	}
}
