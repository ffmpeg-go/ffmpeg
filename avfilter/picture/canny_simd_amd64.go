// edges and measurements of rows, with vectors
// Copyright (c) 2012-2014 Clément Bœsch <u pkh me>
// Copyright (c) 2021 Thilo Borgmann <thilo.borgmann _at_ mail.de>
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

// Ported to Go from libavfilter/edge_common.c, libavfilter/vf_idet.c and libavfilter/vf_normalize.c in FFmpeg 9.1.

//go:build goexperiment.simd

package picture

import (
	"simd/archsimd"
	"slices"

	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	supported := archsimd.X86.AVX2()
	smoothRow.Add("avx2", smoothRowAVX2, supported)
	sumChanges.Add("avx2", sumChangesAVX2, supported)
	secondByteDifferences.Add("avx2", secondByteDifferencesAVX2, supported)
	secondWordDifferences.Add("avx2", secondWordDifferencesAVX2, supported)
	byteExtremes.Add("avx2", byteExtremesAVX2, supported)
	wordExtremes.Add("avx2", wordExtremesAVX2, supported)
}

// bytesToWords reads 16 values with 8 bits.
//
// Parameters:
//   - row: the values.
func bytesToWords(row []uint8) words {
	return archsimd.LoadUint8x16(row).ExtendToUint16().BitsToInt16()
}

// smoothRowAVX2 is a version of [smoothRowPlain].
//
// Parameters: refer to smoothRowPlain.
func smoothRowAVX2(dst []uint8, rows [][]uint8) {
	const shift = 7
	// The largest sum is 159*255. A multiplication and a shift are a division by 159 for all sums.
	factor := archsimd.BroadcastUint16x16(1<<(16+shift)/159 + 1)
	five, nine := archsimd.BroadcastUint16x16(5), archsimd.BroadcastUint16x16(9)
	twelve, fifteen := archsimd.BroadcastUint16x16(12), archsimd.BroadcastUint16x16(15)
	a, b, c, d, e := rows[0], rows[1], rows[2], rows[3], rows[4]
	outer := func(x int) archsimd.Uint16x16 { return bytesToWords(a[x:]).Add(bytesToWords(e[x:])).ToBits() }
	inner := func(x int) archsimd.Uint16x16 { return bytesToWords(b[x:]).Add(bytesToWords(d[x:])).ToBits() }
	center := func(x int) archsimd.Uint16x16 { return bytesToWords(c[x:]).ToBits() }
	last := len(dst) - 18 // The position of the last vector.
	if last < 2 {
		smoothRowPlain(dst, rows)
		return
	}
	for x := 2; ; x += 16 {
		x = min(x, last) // The last vector can contain some values a second time.
		sum := outer(x - 2).Add(outer(x + 2)).ShiftAllLeft(1)
		sum = sum.Add(outer(x - 1).Add(outer(x + 1)).Add(inner(x - 2)).Add(inner(x + 2)).ShiftAllLeft(2))
		sum = sum.Add(outer(x).Add(center(x - 2)).Add(center(x + 2)).Mul(five))
		sum = sum.Add(inner(x - 1).Add(inner(x + 1)).Mul(nine))
		sum = sum.Add(inner(x).Add(center(x - 1)).Add(center(x + 1)).Mul(twelve))
		sum = sum.Add(center(x).Mul(fifteen))
		sum = sum.MulHigh(factor).ShiftAllRight(shift) // The values are smaller than 256.
		lowBytes(sum.GetLo(), sum.GetHi()).Store(dst[x:])
		if x == last {
			break
		}
	}
	archsimd.ClearAVXUpperBits()
}

// sumChangesAVX2 is a version of [sumChangesPlain].
//
// Parameters: refer to sumChangesPlain.
func sumChangesAVX2(sums []uint16, across, down []int16, above, row, below []uint8) {
	last := len(sums) - 17 // The position of the last vector.
	if last < 1 {
		sumChangesPlain(sums, across, down, above, row, below)
		return
	}
	for x := 1; ; x += 16 {
		x = min(x, last) // The last vector can contain some values a second time.
		corners := bytesToWords(below[x+1:]).Sub(bytesToWords(above[x-1:]))
		others := bytesToWords(below[x-1:]).Sub(bytesToWords(above[x+1:]))
		dx := corners.Sub(others).Add(bytesToWords(row[x+1:]).Sub(bytesToWords(row[x-1:])).ShiftAllLeft(1))
		dy := corners.Add(others).Add(bytesToWords(below[x:]).Sub(bytesToWords(above[x:])).ShiftAllLeft(1))
		dx.Abs().Add(dy.Abs()).ToBits().Store(sums[x:])
		dx.Store(across[x:])
		dy.Store(down[x:])
		if x == last {
			break
		}
	}
	archsimd.ClearAVXUpperBits()
}

// total adds the numbers in a vector.
//
// Parameters:
//   - v: the numbers.
func total(v archsimd.Uint64x4) int64 {
	half := v.GetLo().Add(v.GetHi())
	return int64(half.GetElem(0) + half.GetElem(1))
}

// secondByteDifferencesAVX2 is a version of [secondDifferences] for values with 8 bits.
//
// Parameters: refer to secondDifferences.
func secondByteDifferencesAVX2(above, row, below []byte) int64 {
	sum := archsimd.Uint64x4{}
	for len(above) >= 16 && len(row) >= 16 && len(below) >= 16 {
		difference := bytesToWords(above).Add(bytesToWords(below)).Sub(bytesToWords(row).ShiftAllLeft(1)).Abs()
		// The sum of the absolute differences between the bytes and zero is the sum of the bytes.
		low := difference.And(archsimd.BroadcastInt16x16(255)).ToBits().ReshapeToUint8s()
		high := difference.ToBits().ShiftAllRight(8).ReshapeToUint8s()
		sum = sum.Add(low.SumOf8AbsDiff(archsimd.Uint8x32{})).Add(high.SumOf8AbsDiff(archsimd.Uint8x32{}).ShiftAllLeft(8))
		above, row, below = above[16:], row[16:], below[16:]
	}
	result := total(sum)
	archsimd.ClearAVXUpperBits()
	return result + secondDifferences[uint8](above, row, below)
}

// secondWordDifferencesAVX2 is a version of [secondDifferences] for values with more than 8 bits.
//
// Parameters: refer to secondDifferences.
func secondWordDifferencesAVX2(above, row, below []byte) int64 {
	a, v, b := avutil.View[uint16](above), avutil.View[uint16](row), avutil.View[uint16](below)
	sum, low := archsimd.Uint64x4{}, archsimd.BroadcastUint64x4(1<<32-1)
	at := 0
	for ; at+8 <= len(v); at += 8 {
		difference := integers(a[at:]).Add(integers(b[at:])).Sub(integers(v[at:]).ShiftAllLeft(1)).Abs().ToBits().ReshapeToUint64s()
		sum = sum.Add(difference.And(low)).Add(difference.ShiftAllRight(32))
	}
	result := total(sum)
	archsimd.ClearAVXUpperBits()
	return result + secondDifferences[uint16](above[2*at:], row[2*at:], below[2*at:])
}

// byteExtremesAVX2 is a version of [plainExtremes] for values with 8 bits.
//
// Parameters: refer to plainExtremes.
func byteExtremesAVX2(values []uint8) (low, high uint8) {
	if len(values) < 32 {
		return plainExtremes(values)
	}
	least := archsimd.LoadUint8x32(values[len(values)-32:]) // This vector includes the values after the last full vector.
	most := least
	for ; len(values) >= 32; values = values[32:] {
		v := archsimd.LoadUint8x32(values)
		least, most = least.Min(v), most.Max(v)
	}
	var a, b [32]uint8
	least.StoreArray(&a)
	most.StoreArray(&b)
	archsimd.ClearAVXUpperBits()
	return slices.Min(a[:]), slices.Max(b[:])
}

// wordExtremesAVX2 is a version of [plainExtremes] for values with more than 8 bits.
//
// Parameters: refer to plainExtremes.
func wordExtremesAVX2(values []uint16) (low, high uint16) {
	if len(values) < 16 {
		return plainExtremes(values)
	}
	least := archsimd.LoadUint16x16(values[len(values)-16:]) // This vector includes the values after the last full vector.
	most := least
	for ; len(values) >= 16; values = values[16:] {
		v := archsimd.LoadUint16x16(values)
		least, most = least.Min(v), most.Max(v)
	}
	var a, b [16]uint16
	least.StoreArray(&a)
	most.StoreArray(&b)
	archsimd.ClearAVXUpperBits()
	return slices.Min(a[:]), slices.Max(b[:])
}
