// Vector versions of the functions for the filter colorspace.
// Copyright (c) 2016 Ronald S. Bultje <rsbultje@gmail.com>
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

//go:build goexperiment.simd

package picture

import "simd/archsimd"

func init() {
	supported := archsimd.X86.AVX2()
	mixWords.Add("avx2", mixWordsAVX2, supported)
	meanWords.Add("avx2", meanWordsAVX2, supported)
	repeatWords.Add("avx2", repeatWordsAVX2, supported)
}

// mixWordsAVX2 is a version of [mixWordsPlain].
//
// Parameters: refer to mixWordsPlain.
func mixWordsAVX2(dst, a, b, c []int16, m *wordMix) {
	first, second := factorPair(m.factors[0], m.factors[1]), factorPair(m.factors[2], 0)
	round, offset, shift := archsimd.BroadcastInt32x8(m.round), archsimd.BroadcastInt32x8(m.offset), archsimd.BroadcastUint32x8(uint32(m.shift))
	low, high := archsimd.BroadcastInt16x16(m.low), archsimd.BroadcastInt16x16(m.high)
	for len(dst) >= 16 && len(a) >= 16 && len(b) >= 16 && len(c) >= 16 {
		v, w, u := archsimd.LoadInt16x16(a), archsimd.LoadInt16x16(b), archsimd.LoadInt16x16(c)
		left := v.InterleaveLoGrouped(w).DotProductPairs(first).Add(u.InterleaveLoGrouped(u).DotProductPairs(second))
		right := v.InterleaveHiGrouped(w).DotProductPairs(first).Add(u.InterleaveHiGrouped(u).DotProductPairs(second))
		left, right = left.Add(round).ShiftRight(shift).Add(offset), right.Add(round).ShiftRight(shift).Add(offset)
		left.SaturateToInt16ConcatGrouped(right).Max(low).Min(high).Store(dst)
		dst, a, b, c = dst[16:], a[16:], b[16:], c[16:]
	}
	archsimd.ClearAVXUpperBits()
	mixWordsPlain(dst, a, b, c, m)
}

// meanWordsAVX2 is a version of [meanWordsPlain].
//
// Parameters: refer to meanWordsPlain.
func meanWordsAVX2(dst, a, b []int16) {
	ones, round, shift := archsimd.BroadcastInt16x16(1), archsimd.BroadcastInt32x8(2), archsimd.BroadcastUint32x8(2)
	for len(dst) >= 8 && len(a) >= 16 && len(b) >= 16 {
		sum := archsimd.LoadInt16x16(a).DotProductPairs(ones).Add(archsimd.LoadInt16x16(b).DotProductPairs(ones))
		sum = sum.Add(round).ShiftRight(shift)
		sum.GetLo().SaturateToInt16Concat(sum.GetHi()).Store(dst)
		dst, a, b = dst[8:], a[16:], b[16:]
	}
	archsimd.ClearAVXUpperBits()
	meanWordsPlain(dst, a, b)
}

// repeatWordsAVX2 is a version of [repeatWordsPlain].
//
// Parameters: refer to repeatWordsPlain.
func repeatWordsAVX2(dst, src []int16) {
	twice := archsimd.BroadcastUint32x8(1<<16 + 1)
	for len(dst) >= 16 && len(src) >= 8 {
		archsimd.LoadInt16x8(src).ToBits().ExtendToUint32().Mul(twice).ReshapeToUint16s().BitsToInt16().Store(dst)
		dst, src = dst[16:], src[8:]
	}
	archsimd.ClearAVXUpperBits()
	repeatWordsPlain(dst, src)
}
