// Vector code for the quantizer of the MPEG video encoders
// Copyright (c) 2000, 2001 Fabrice Bellard
// Copyright (c) 2002-2004 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libavcodec/mpegvideo_enc.c in FFmpeg 9.1.

//go:build goexperiment.simd

package mpegenc

import "simd/archsimd"

func init() { quantizeLevels.Add("avx2", quantizeAllAVX2, archsimd.X86.AVX2()) }

// quantizeWide quantizes eight coefficients.
//
// Parameters:
//   - v: the coefficients.
//   - factors: the factors for them.
//   - bias: the bias for each of them.
//
// It returns the absolute levels.
func quantizeWide(v archsimd.Int32x8, factors archsimd.Uint32x8, bias archsimd.Int64x4) archsimd.Int32x8 {
	// The products have 64 bits. Thus each vector has the products for only the even or the odd coefficients.
	size, least := v.Abs().ToBits(), archsimd.BroadcastInt64x4(1<<factorShift-1)
	even := size.MulWidenEven(factors).BitsToInt64().Add(bias)
	odd := size.AsUint64x4().ShiftAllRight(32).AsUint32x8().
		MulWidenEven(factors.AsUint64x4().ShiftAllRight(32).AsUint32x8()).BitsToInt64().Add(bias)
	low := even.ToBits().ShiftAllRight(factorShift).Masked(even.Greater(least))
	high := odd.ToBits().ShiftAllRight(factorShift).Masked(odd.Greater(least))
	return low.Or(high.ShiftAllLeft(32)).AsInt32x8()
}

// quantizeAllAVX2 is [quantizeAll] with vectors.
//
// Parameters: refer to quantizeAll.
func quantizeAllAVX2(b *block, factors *[64]int32, bias int64, ranks *[64]uint8) (rank, all int) {
	// In a function that returns a value from a vector, the compiler can move the last operations after ClearAVXUpperBits.
	rank, all = quantizeVectors(b, factors, bias, ranks)
	archsimd.ClearAVXUpperBits()
	return rank, all
}

// quantizeVectors does the work of [quantizeAllAVX2]. It leaves data in the upper halves of the vectors.
//
// Parameters: refer to quantizeAll.
//
//go:noinline
func quantizeVectors(b *block, factors *[64]int32, bias int64, ranks *[64]uint8) (rank, all int) {
	wideBias, low := archsimd.BroadcastInt64x4(bias), archsimd.BroadcastInt32x8(0xFFFF)
	bits, largest, zero := archsimd.BroadcastInt32x8(0), archsimd.BroadcastUint16x16(0), archsimd.BroadcastUint16x16(0)
	for i := 0; i < 64; i += 16 {
		to := (*[16]int16)(b[i:])
		words := archsimd.LoadInt16x16Array(to)
		v, w := words.GetLo().ExtendToInt32(), words.GetHi().ExtendToInt32()
		p := quantizeWide(v, archsimd.LoadInt32x8Array((*[8]int32)(factors[i:])).ToBits(), wideBias)
		q := quantizeWide(w, archsimd.LoadInt32x8Array((*[8]int32)(factors[i+8:])).ToBits(), wideBias)
		bits = bits.Or(p).Or(q)
		p, q = p.MulSign(v).And(low), q.MulSign(w).And(low)
		levels := p.ConcatPermute128Scalars(0, 2, q).SaturateToUint16ConcatGrouped(p.ConcatPermute128Scalars(1, 3, q))
		levels.BitsToInt16().StoreArray(to)
		order := archsimd.LoadUint8x16Array((*[16]uint8)(ranks[i:])).ExtendToUint16()
		largest = largest.Max(order.Masked(levels.NotEqual(zero)))
	}
	half := bits.GetLo().Or(bits.GetHi()).AsUint64x2()
	pair := half.GetElem(0) | half.GetElem(1)
	most := largest.GetLo().Max(largest.GetHi())
	most = most.Max(most.AsUint64x2().InterleaveHi(most.AsUint64x2()).AsUint16x8())
	four := most.AsUint64x2().GetElem(0)
	return int(max(four&0xFF, four>>16&0xFF, four>>32&0xFF, four>>48)), int(uint32(pair) | uint32(pair>>32))
}
