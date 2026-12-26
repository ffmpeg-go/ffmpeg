// Vector versions of the functions for the mixture of blocks.
// Copyright (c) 2014-2015 Michael Niedermayer <michaelni@gmx.at>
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

import (
	"encoding/binary"
	"simd/archsimd"
)

func init() {
	supported := archsimd.X86.AVX2()
	addWeights.Add("avx2", addWeightsAVX2, supported)
	addMixedRow.Add("avx2", addMixedRowAVX2, supported)
	divideRow.Add("avx2", divideRowAVX2, supported)
	mixTimeRows.Add("avx2", mixTimeRowsAVX2, supported)
}

// addWeightsAVX2 is a version of [addWeightsPlain].
//
// Parameters: refer to addWeightsPlain.
func addWeightsAVX2(dst, src []uint32) {
	for len(dst) >= 8 && len(src) >= 8 {
		archsimd.LoadUint32x8(dst).Add(archsimd.LoadUint32x8(src)).Store(dst)
		dst, src = dst[8:], src[8:]
	}
	archsimd.ClearAVXUpperBits()
	addWeightsPlain(dst, src)
}

// mixTimes mixes 8 pixels of two rows. The result is multiplied by wholeTime.
//
// Parameters:
//   - a, b: the rows.
//   - factors: the quantities of the two rows.
func mixTimes(a, b []uint8, factors archsimd.Int16x16) archsimd.Int32x8 {
	pixels := loadPair(a, b)
	pairs := pixels.ExtendLo8ToUint32().Or(pixels.ReshapeToUint64s().InterleaveHi(archsimd.Uint64x2{}).ReshapeToUint8s().ExtendLo8ToUint32().ShiftAllLeft(16))
	return pairs.ReshapeToUint16s().BitsToInt16().DotProductPairs(factors)
}

// storeLowBytes stores eight numbers from 0 to 255 as bytes.
//
// Parameters:
//   - v: the numbers.
//   - dst: receives the bytes.
func storeLowBytes(v archsimd.Int32x8, dst []uint8) {
	words := v.GetLo().SaturateToUint16Concat(v.GetHi())
	binary.LittleEndian.PutUint64(dst, lowBytes(words, words).ReshapeToUint64s().GetElem(0))
}

// addMixedRowAVX2 is a version of [addMixedRowPlain].
//
// Parameters: refer to addMixedRowPlain.
func addMixedRowAVX2(sums, weights []uint32, a, b []uint8, part int) {
	factors := factorPair(int16(part), int16(wholeTime-part))
	for len(sums) >= 8 && len(weights) >= 8 && len(a) >= 8 && len(b) >= 8 {
		mixed := mixTimes(a, b, factors).ToBits()
		archsimd.LoadUint32x8(sums).Add(mixed.Mul(archsimd.LoadUint32x8(weights))).Store(sums)
		sums, weights, a, b = sums[8:], weights[8:], a[8:], b[8:]
	}
	archsimd.ClearAVXUpperBits()
	addMixedRowPlain(sums, weights, a, b, part)
}

// divideRowAVX2 is a version of [divideRowPlain].
//
// Parameters: refer to divideRowPlain.
func divideRowAVX2(dst []uint8, sums, totals []uint32) {
	half, whole := archsimd.BroadcastInt32x8(wholeTime/2), archsimd.BroadcastInt32x8(wholeTime)
	zero, one := archsimd.Int32x8{}, archsimd.BroadcastInt32x8(1)
	for len(dst) >= 8 && len(sums) >= 8 && len(totals) >= 8 {
		total := archsimd.LoadUint32x8(totals).BitsToInt32()
		empty := total.Equal(zero)
		// The caller calculates the pixels that have no weight. A divisor that is not zero prevents incorrect numbers here.
		total = total.Max(one)
		value, divisor := archsimd.LoadUint32x8(sums).BitsToInt32().Add(total.Mul(half)), total.Mul(whole)
		// The result of the division can be incorrect by 1, because 32 bits are not sufficient for the value.
		result := value.ConvertToFloat32().Div(divisor.ConvertToFloat32()).ConvertToInt32()
		rest := value.Sub(result.Mul(divisor))
		result = result.Add(rest.Less(zero).ToInt32x8()).Sub(rest.GreaterEqual(divisor).ToInt32x8())
		result = result.AndNot(empty.ToInt32x8())
		storeLowBytes(result, dst)
		dst, sums, totals = dst[8:], sums[8:], totals[8:]
	}
	archsimd.ClearAVXUpperBits()
	divideRowPlain(dst, sums, totals)
}

// mixTimeRowsAVX2 is a version of [mixTimeRowsPlain].
//
// Parameters: refer to mixTimeRowsPlain.
func mixTimeRowsAVX2(dst, a, b []uint8, part int) {
	factors, half := factorPair(int16(part), int16(wholeTime-part)), archsimd.BroadcastInt32x8(wholeTime/2)
	for len(dst) >= 8 && len(a) >= 8 && len(b) >= 8 {
		storeLowBytes(mixTimes(a, b, factors).Add(half).ShiftAllRight(10), dst)
		dst, a, b = dst[8:], a[8:], b[8:]
	}
	archsimd.ClearAVXUpperBits()
	mixTimeRowsPlain(dst, a, b, part)
}
