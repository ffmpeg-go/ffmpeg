//go:build goexperiment.simd && (amd64 || arm64)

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

package ac3

import (
	"math"
	_ "simd/archsimd" // The compiler can then inline the methods of the vectors.

	"github.com/avsuite-go/ffmpeg/internal/vec"
)

func init() {
	supported := vec.HasAVX2()
	toFixed.Add(vec.NameAVX2, toFixedAVX2, supported)
	extractExponents.Add(vec.NameAVX2, extractExponentsAVX2, supported)
	minimum.Add(vec.NameAVX2, minimumAVX2, supported)
	difference.Add(vec.NameAVX2, differenceAVX2, supported)
}

// toFixedAVX2 is the AVX2 version of toFixed.
func toFixedAVX2(dst []int32, src []float32) {
	// The result for a number that has more than 32 bits is one of these values. It depends on the processor.
	low, high := vec.BroadcastInt32x8(math.MinInt32), vec.BroadcastInt32x8(math.MaxInt32)
	factor := vec.BroadcastFloat32x8(1 << 24)
	i := 0
	for ; i+8 <= len(src); i += 8 {
		v := vec.LoadFloat32x8(src[i:]).Mul(factor).Round().ConvertToInt32()
		if v.Equal(low).Or(v.Equal(high)).ToBits() != 0 {
			toFixedPlain(dst[i:i+8], src[i:i+8])
			continue
		}
		v.Store(dst[i:])
	}
	vec.ClearUpperHalves()
	toFixedPlain(dst[i:], src[i:])
}

// packBytes puts the bytes with the same position in their group of 32 bits together. packOrder then puts the groups in the
// usual order, because the first operation has an effect only in each half of a vector.
var (
	packBytes = [32]int8{
		0, 4, 8, 12, 1, 5, 9, 13, 2, 6, 10, 14, 3, 7, 11, 15, 0, 4, 8, 12, 1, 5, 9, 13, 2, 6, 10, 14, 3, 7, 11, 15,
	}
	packOrder = [8]uint32{0, 4, 1, 5, 2, 6, 3, 7}
)

// extractExponentsAVX2 is the AVX2 version of extractExponents.
func extractExponentsAVX2(dst []uint8, src []int32) {
	largest, base := vec.BroadcastInt32x8(24), vec.BroadcastInt32x8(127+23)
	mask := vec.BroadcastInt32x8(0xFF)
	bytes, order := vec.LoadInt8x32Array(&packBytes), vec.LoadUint32x8Array(&packOrder)
	// exponents calculates eight exponents. A conversion to a floating-point number finds the position of the first bit.
	exponents := func(src []int32) vec.Int32x8 {
		v := vec.LoadInt32x8(src).Abs()
		v = v.AndNot(v.AsUint32x8().ShiftAllRight(1).AsInt32x8()) // This prevents an effect of the rounding.
		position := v.ConvertToFloat32().AsUint32x8().ShiftAllLeft(1).ShiftAllRight(24).AsInt32x8()
		return base.Sub(position).Min(largest).And(mask)
	}
	i := 0
	for ; i+32 <= len(src); i += 32 {
		// Each group of 32 bits gets one exponent from each of the four vectors.
		low := exponents(src[i:]).Or(exponents(src[i+8:]).ShiftAllLeft(8))
		high := exponents(src[i+16:]).Or(exponents(src[i+24:]).ShiftAllLeft(8))
		all := low.Or(high.ShiftAllLeft(16)).AsUint8x32().PermuteOrZeroGrouped(bytes)
		all.AsUint32x8().Permute(order).AsUint8x32().Store(dst[i:])
	}
	vec.ClearUpperHalves()
	extractExponentsPlain(dst[i:], src[i:])
}

// minimumAVX2 is the AVX2 version of minimum.
func minimumAVX2(dst, src *[blockSize]uint8) {
	for i := 0; i < blockSize; i += 32 {
		vec.LoadUint8x32(dst[i:]).Min(vec.LoadUint8x32(src[i:])).Store(dst[i:])
	}
	vec.ClearUpperHalves()
}

// differenceAVX2 is the AVX2 version of difference.
func differenceAVX2(a, b *[blockSize]uint8) int {
	sum := vec.BroadcastUint64x4(0)
	for i := 0; i < blockSize; i += 32 {
		sum = sum.Add(vec.LoadUint8x32(a[i:]).SumOf8AbsDiff(vec.LoadUint8x32(b[i:])))
	}
	half := sum.GetLo().Add(sum.GetHi())
	result := int(half.GetElem(0) + half.GetElem(1))
	vec.ClearUpperHalves()
	return result
}
