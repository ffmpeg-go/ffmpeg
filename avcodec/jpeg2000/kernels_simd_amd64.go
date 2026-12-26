// The calculations of JPEG 2000 with vectors
// Copyright (c) 2007 Kamil Nowosad
// Copyright (c) 2013 Nicolas Bertrand <nicoinattendu@gmail.com>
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

// Ported to Go from libavcodec/jpeg2000dwt.c and libavcodec/jpeg2000dsp.c and libavcodec/jpeg2000dec.c in FFmpeg 9.1.

//go:build goexperiment.simd

package jpeg2000

import (
	"math"
	"simd/archsimd"
)

const lanes = 8 // The number of values in a vector.

func init() {
	isPossible := archsimd.X86.AVX2()
	liftFloat.Add("avx2", liftFloatAVX2, isPossible)
	liftIntegerLow.Add("avx2", liftIntegerLowAVX2, isPossible)
	liftIntegerHigh.Add("avx2", liftIntegerHighAVX2, isPossible)
	scaleFloat.Add("avx2", scaleFloatAVX2, isPossible)
	mixFloat.Add("avx2", mixFloatAVX2, isPossible)
	mixInteger.Add("avx2", mixIntegerAVX2, isPossible)
	roundFloat.Add("avx2", roundFloatAVX2, isPossible)
	clipInteger.Add("avx2", clipIntegerAVX2, isPossible)
}

// liftFloatAVX2 is [liftFloatPlain] with vectors.
//
// Parameters: refer to liftFloatPlain.
func liftFloatAVX2(dst, a, b []float32, factor float32) {
	a, b = a[:len(dst)], b[:len(dst)]
	f, i := archsimd.BroadcastFloat32x8(factor), 0
	for ; i <= len(dst)-lanes; i += lanes {
		sum := archsimd.LoadFloat32x8(a[i:]).Add(archsimd.LoadFloat32x8(b[i:]))
		archsimd.LoadFloat32x8(dst[i:]).Add(sum.Mul(f)).Store(dst[i:])
	}
	archsimd.ClearAVXUpperBits()
	liftFloatPlain(dst[i:], a[i:], b[i:], factor)
}

// liftIntegerLowAVX2 is [liftIntegerLowPlain] with vectors.
//
// Parameters: refer to [lifting].
func liftIntegerLowAVX2(dst, a, b []int32) {
	a, b = a[:len(dst)], b[:len(dst)]
	two, i := archsimd.BroadcastInt32x8(2), 0
	for ; i <= len(dst)-lanes; i += lanes {
		sum := archsimd.LoadInt32x8(a[i:]).Add(archsimd.LoadInt32x8(b[i:])).Add(two)
		archsimd.LoadInt32x8(dst[i:]).Sub(sum.ShiftAllRight(2)).Store(dst[i:])
	}
	archsimd.ClearAVXUpperBits()
	liftIntegerLowPlain(dst[i:], a[i:], b[i:])
}

// liftIntegerHighAVX2 is [liftIntegerHighPlain] with vectors.
//
// Parameters: refer to [lifting].
func liftIntegerHighAVX2(dst, a, b []int32) {
	a, b = a[:len(dst)], b[:len(dst)]
	i := 0
	for ; i <= len(dst)-lanes; i += lanes {
		sum := archsimd.LoadInt32x8(a[i:]).Add(archsimd.LoadInt32x8(b[i:]))
		archsimd.LoadInt32x8(dst[i:]).Add(sum.ShiftAllRight(1)).Store(dst[i:])
	}
	archsimd.ClearAVXUpperBits()
	liftIntegerHighPlain(dst[i:], a[i:], b[i:])
}

// scaleFloatAVX2 is [scaleFloatPlain] with vectors.
//
// Parameters: refer to scaleFloatPlain.
func scaleFloatAVX2(dst []float32, src []uint32, step float32) {
	dst = dst[:len(src)]
	f, i := archsimd.BroadcastFloat32x8(step), 0
	for ; i <= len(src)-lanes; i += lanes {
		v := archsimd.LoadUint32x8(src[i:]).AsInt32x8()
		// Convert the sign and the magnitude to the usual form of a number.
		sign := v.ShiftAllRight(31)
		magnitude := v.ShiftAllLeft(1).AsUint32x8().ShiftAllRight(1).AsInt32x8()
		magnitude.Xor(sign).Sub(sign).ConvertToFloat32().Mul(f).Store(dst[i:])
	}
	archsimd.ClearAVXUpperBits()
	scaleFloatPlain(dst[i:], src[i:], step)
}

// mixFloatAVX2 is [mixFloatPlain] with vectors.
//
// Parameters: refer to mixFloatPlain.
func mixFloatAVX2(a, b, c []float32) {
	b, c = b[:len(a)], c[:len(a)]
	factor, i := archsimd.BroadcastFloat32x8, 0
	redV, greenU, greenV, blueU := factor(1.402), factor(0.34413), factor(0.71414), factor(1.772)
	for ; i <= len(a)-lanes; i += lanes {
		y, u, v := archsimd.LoadFloat32x8(a[i:]), archsimd.LoadFloat32x8(b[i:]), archsimd.LoadFloat32x8(c[i:])
		y.Add(v.Mul(redV)).Store(a[i:])
		y.Sub(u.Mul(greenU)).Sub(v.Mul(greenV)).Store(b[i:])
		y.Add(u.Mul(blueU)).Store(c[i:])
	}
	archsimd.ClearAVXUpperBits()
	mixFloatPlain(a[i:], b[i:], c[i:])
}

// mixIntegerAVX2 is [mixIntegerPlain] with vectors.
//
// Parameters: refer to mixFloatPlain.
func mixIntegerAVX2(a, b, c []int32) {
	b, c = b[:len(a)], c[:len(a)]
	i := 0
	for ; i <= len(a)-lanes; i += lanes {
		y, u, v := archsimd.LoadInt32x8(a[i:]), archsimd.LoadInt32x8(b[i:]), archsimd.LoadInt32x8(c[i:])
		green := y.Sub(u.Add(v).ShiftAllRight(2))
		green.Add(v).Store(a[i:])
		green.Store(b[i:])
		green.Add(u).Store(c[i:])
	}
	archsimd.ClearAVXUpperBits()
	mixIntegerPlain(a[i:], b[i:], c[i:])
}

// A vectorRange is a [sampleRange] in vectors.
type vectorRange struct {
	middle, zero, most archsimd.Int32x8
	shift              archsimd.Uint32x8
}

// vectors returns the range in vectors.
func (r sampleRange) vectors() vectorRange {
	return vectorRange{
		archsimd.BroadcastInt32x8(1 << (r.bits - 1)), archsimd.BroadcastInt32x8(0), archsimd.BroadcastInt32x8(1<<r.bits - 1),
		archsimd.BroadcastUint32x8(uint32(r.shift)),
	}
}

// limit is [sampleRange.limit] for 8 values. It writes the result.
//
// Parameters:
//   - dst: the result.
//   - v: the samples.
func (r *vectorRange) limit(dst []uint16, v archsimd.Int32x8) {
	v = v.Add(r.middle).Max(r.zero).Min(r.most).ShiftLeft(r.shift)
	v.GetLo().SaturateToUint16Concat(v.GetHi()).Store(dst)
}

// roundFloatAVX2 is [roundFloatPlain] with vectors.
//
// Parameters: refer to roundFloatPlain.
func roundFloatAVX2(dst []uint16, src []float32, r sampleRange) {
	dst = dst[:len(src)]
	limits, overflow, i := r.vectors(), archsimd.BroadcastInt32x8(math.MinInt32), 0
	for ; i <= len(src)-lanes; i += lanes {
		v := archsimd.LoadFloat32x8(src[i:]).Round().ConvertToInt32()
		if v.Equal(overflow).ToBits() != 0 {
			// The value does not have 32 bits.
			archsimd.ClearAVXUpperBits()
			roundFloatPlain(dst[i:][:lanes], src[i:][:lanes], r)
			continue
		}
		limits.limit(dst[i:], v)
	}
	archsimd.ClearAVXUpperBits()
	roundFloatPlain(dst[i:], src[i:], r)
}

// clipIntegerAVX2 is [clipIntegerPlain] with vectors.
//
// Parameters: refer to clipIntegerPlain.
func clipIntegerAVX2(dst []uint16, src []int32, r sampleRange) {
	dst = dst[:len(src)]
	limits, i := r.vectors(), 0
	for ; i <= len(src)-lanes; i += lanes {
		limits.limit(dst[i:], archsimd.LoadInt32x8(src[i:]))
	}
	archsimd.ClearAVXUpperBits()
	clipIntegerPlain(dst[i:], src[i:], r)
}
