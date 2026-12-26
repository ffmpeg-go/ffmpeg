// vector versions of the color filters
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
	supported := archsimd.X86.AVX2() && archsimd.X86.FMA()
	bytesToFloats.Add("avx2", bytesToFloatsAVX2, supported)
	wordsToFloats.Add("avx2", wordsToFloatsAVX2, supported)
	floatsToBytes.Add("avx2", floatsToBytesAVX2, supported)
	floatsToWords.Add("avx2", floatsToWordsAVX2, supported)
	scaleRow.Add("avx2", scaleRowAVX2, supported)
	tetrahedralRow.Add("fma", tetrahedralRowFMA, supported)
}

// bytesToFloatsAVX2 is [convertToFloats] for values with 8 bits.
//
// Parameters: refer to convertToFloats.
func bytesToFloatsAVX2(dst []float32, src []uint8) {
	for len(dst) >= 16 && len(src) >= 16 {
		wide := archsimd.LoadUint8x16(src).ExtendToUint16()
		wide.GetLo().ExtendToUint32().BitsToInt32().ConvertToFloat32().Store(dst)
		wide.GetHi().ExtendToUint32().BitsToInt32().ConvertToFloat32().Store(dst[8:])
		dst, src = dst[16:], src[16:]
	}
	archsimd.ClearAVXUpperBits()
	convertToFloats(dst, src)
}

// wordsToFloatsAVX2 is [convertToFloats] for values with 16 bits.
//
// Parameters: refer to convertToFloats.
func wordsToFloatsAVX2(dst []float32, src []uint16) {
	for len(dst) >= 8 && len(src) >= 8 {
		archsimd.LoadUint16x8(src).ExtendToUint32().BitsToInt32().ConvertToFloat32().Store(dst)
		dst, src = dst[8:], src[8:]
	}
	archsimd.ClearAVXUpperBits()
	convertToFloats(dst, src)
}

// truncateFloats converts 8 numbers to integers with 16 bits.
//
// Parameters:
//   - src: the numbers.
//   - limit: the largest value.
func truncateFloats(src []float32, limit archsimd.Float32x8) archsimd.Uint16x8 {
	// The function Max returns its parameter if the value is not a number.
	v := archsimd.LoadFloat32x8(src).Max(archsimd.Float32x8{}).Min(limit).ConvertToInt32()
	return v.GetLo().SaturateToUint16Concat(v.GetHi())
}

// floatsToWordsAVX2 is [convertToIntegers] for values with 16 bits.
//
// Parameters: refer to convertToIntegers.
func floatsToWordsAVX2(dst []uint16, src []float32, limit float32) {
	high := archsimd.BroadcastFloat32x8(limit)
	for len(dst) >= 8 && len(src) >= 8 {
		truncateFloats(src, high).Store(dst)
		dst, src = dst[8:], src[8:]
	}
	archsimd.ClearAVXUpperBits()
	convertToIntegers(dst, src, limit)
}

// floatsToBytesAVX2 is [convertToIntegers] for values with 8 bits.
//
// Parameters: refer to convertToIntegers.
func floatsToBytesAVX2(dst []uint8, src []float32, limit float32) {
	high := archsimd.BroadcastFloat32x8(limit)
	for len(dst) >= 16 && len(src) >= 16 {
		lowBytes(truncateFloats(src, high), truncateFloats(src[8:], high)).Store(dst)
		dst, src = dst[16:], src[16:]
	}
	archsimd.ClearAVXUpperBits()
	convertToIntegers(dst, src, limit)
}

// scaleRowAVX2 is a version of [scaleRowPlain].
//
// Parameters: refer to scaleRowPlain.
func scaleRowAVX2(row []float32, first, second, limit float32) {
	a, b, high := archsimd.BroadcastFloat32x8(first), archsimd.BroadcastFloat32x8(second), archsimd.BroadcastFloat32x8(limit)
	for len(row) >= 8 {
		archsimd.LoadFloat32x8(row).Mul(a).Mul(b).Max(archsimd.Float32x8{}).Min(high).Store(row)
		row = row[8:]
	}
	archsimd.ClearAVXUpperBits()
	scaleRowPlain(row, first, second, limit)
}

// tetrahedralRowFMA is a version of [tetrahedralRowPlain]. One vector has the channels of a color.
//
// Parameters: refer to tetrahedralRowPlain.
func tetrahedralRowFMA(c *cubeTable, rs, gs, bs []float32, limit float32) {
	var t tetrahedron
	factor := archsimd.BroadcastFloat32x4(limit)
	for i := range rs {
		t.find(c, rs[i], gs[i], bs[i])
		term := func(j int) (point, weight archsimd.Float32x4) {
			return archsimd.LoadFloat32x4Array(t.points[j]), archsimd.BroadcastFloat32x4(t.weights[j])
		}
		p, weightP := term(0)
		q, weightQ := term(1)
		r, weightR := term(2)
		s, weightS := term(3)
		sum := p.Mul(weightP)
		if c.fused {
			sum = s.MulAdd(weightS, r.MulAdd(weightR, q.MulAdd(weightQ, sum)))
		} else {
			sum = sum.Add(q.Mul(weightQ)).Add(r.Mul(weightR)).Add(s.Mul(weightS))
		}
		sum = sum.Mul(factor)
		rs[i], gs[i], bs[i] = sum.GetElem(0), sum.GetElem(1), sum.GetElem(2)
	}
}
