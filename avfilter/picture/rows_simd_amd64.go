// conversion of the values in a row, with vectors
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
	widen.Add("avx2", widenAVX2, supported)
	narrow.Add("avx2", narrowAVX2, supported)
	fadeBytes.Add("avx2", fadeBytesAVX2, supported)
}

// widenAVX2 is a version of [convertRow] for more bits.
//
// Parameters: refer to convertRow.
func widenAVX2(dst []uint16, src []uint8) {
	for len(dst) >= 16 && len(src) >= 16 {
		archsimd.LoadUint8x16(src).ExtendToUint16().Store(dst)
		dst, src = dst[16:], src[16:]
	}
	archsimd.ClearAVXUpperBits()
	convertRow(dst, src)
}

// narrowAVX2 is a version of [convertRow] for fewer bits.
//
// Parameters: refer to convertRow.
func narrowAVX2(dst []uint8, src []uint16) {
	for len(dst) >= 16 && len(src) >= 16 {
		lowBytes(archsimd.LoadUint16x8(src), archsimd.LoadUint16x8(src[8:])).Store(dst)
		dst, src = dst[16:], src[16:]
	}
	convertRow(dst, src)
}

// lowBytes returns the low byte of each value.
//
// Parameters:
//   - first, second: the values.
func lowBytes(first, second archsimd.Uint16x8) archsimd.Uint8x16 {
	low := archsimd.LoadInt8x16Array(&lowOrder)
	high := archsimd.LoadInt8x16Array(&highOrder)
	return first.ReshapeToUint8s().PermuteOrZero(low).Or(second.ReshapeToUint8s().PermuteOrZero(high))
}

// These are the positions of the bytes for the two parameters of [lowBytes]. The value -1 makes a zero.
var (
	lowOrder  = [16]int8{0, 2, 4, 6, 8, 10, 12, 14, -1, -1, -1, -1, -1, -1, -1, -1}
	highOrder = [16]int8{-1, -1, -1, -1, -1, -1, -1, -1, 0, 2, 4, 6, 8, 10, 12, 14}
)

// fadeBytesAVX2 is [fadeRow] with vectors.
//
// Parameters: refer to fadeRow.
func fadeBytesAVX2(dst, a, b []uint8, weight float32) {
	weightA, weightB := archsimd.BroadcastFloat32x8(weight), archsimd.BroadcastFloat32x8(1-weight)
	mix := func(a, b archsimd.Uint16x8) archsimd.Uint16x8 {
		v := a.ExtendToUint32().BitsToInt32().ConvertToFloat32().Mul(weightA).
			Add(b.ExtendToUint32().BitsToInt32().ConvertToFloat32().Mul(weightB)).ConvertToInt32()
		return v.GetLo().SaturateToUint16Concat(v.GetHi())
	}
	for len(dst) >= 16 && len(a) >= 16 && len(b) >= 16 {
		wideA, wideB := archsimd.LoadUint8x16(a).ExtendToUint16(), archsimd.LoadUint8x16(b).ExtendToUint16()
		lowBytes(mix(wideA.GetLo(), wideB.GetLo()), mix(wideA.GetHi(), wideB.GetHi())).Store(dst)
		dst, a, b = dst[16:], a[16:], b[16:]
	}
	archsimd.ClearAVXUpperBits()
	fadeRow(dst, a, b, weight)
}
