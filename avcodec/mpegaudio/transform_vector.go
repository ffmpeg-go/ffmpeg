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

package mpegaudio

import (
	_ "simd/archsimd" // The compiler can then inline the methods of the vectors.

	"github.com/avsuite-go/ffmpeg/internal/vec"
)

func init() {
	supported := vec.HasAVX2()
	floatWindow.Add(vec.NameAVX2, floatWindowAVX2, supported)
	fixedSums.Add(vec.NameAVX2, fixedSumsAVX2, supported)
	analysisSums.Add(vec.NameAVX2, analysisSumsAVX2, supported)
}

// windowParts contains the numbers of a window in the order of the vector functions. The first index is the number of the
// product in a sum. The second index is for four products: the first or the second half of the sum j, and the first or the
// second half of the sum 32-j. The third index is j.
type windowParts[T any] [8][4][16]T

// newWindowParts makes the table for a window.
//
// Parameters:
//   - w: the window.
func newWindowParts[S number, T int64 | float32](w *[512]S) *windowParts[T] {
	p := new(windowParts[T])
	for i := range p {
		for j := range 16 {
			for k, at := range [4]int{j, 32 + j, 32 - j, 64 - j} {
				p[i][k][j] = T(w[(64*i+at)&511])
			}
		}
	}
	return p
}

var (
	floatParts = newWindowParts[float32, float32](&floatSynthesis)
	fixedParts = newWindowParts[int32, int64](&fixedSynthesis)
)

// floatWindowAVX2 is the AVX2 version of [floatWindow]. It calculates the samples from 0 to 15 at the same time, and then
// those from 17 to 31, which use the same numbers of the buffer in the opposite order.
//
// Parameters: refer to floatWindow.
func floatWindowAVX2(dst *[bands]float32, buffer *[bands + 512]float32) {
	reverse := vec.LoadUint32x8Array(&[8]uint32{7, 6, 5, 4, 3, 2, 1, 0})
	var a0, a1, b0, b1 vec.Float32x8
	for i := range floatParts {
		w, v := &floatParts[i], (*[64]float32)(buffer[64*i:])
		v0, v1 := vec.LoadFloat32x8(v[16:]), vec.LoadFloat32x8(v[24:])
		a0 = a0.Add(vec.LoadFloat32x8(w[0][:]).Mul(v0))
		a1 = a1.Add(vec.LoadFloat32x8(w[0][8:]).Mul(v1))
		b0 = b0.Sub(vec.LoadFloat32x8(w[2][:]).Mul(v0))
		b1 = b1.Sub(vec.LoadFloat32x8(w[2][8:]).Mul(v1))
	}
	for i := range floatParts {
		w, v := &floatParts[i], (*[64]float32)(buffer[64*i:])
		v0, v1 := vec.LoadFloat32x8(v[41:]).Permute(reverse), vec.LoadFloat32x8(v[33:]).Permute(reverse)
		a0 = a0.Sub(vec.LoadFloat32x8(w[1][:]).Mul(v0))
		a1 = a1.Sub(vec.LoadFloat32x8(w[1][8:]).Mul(v1))
		b0 = b0.Sub(vec.LoadFloat32x8(w[3][:]).Mul(v0))
		b1 = b1.Sub(vec.LoadFloat32x8(w[3][8:]).Mul(v1))
	}
	var last [8]float32
	a0.StoreArray((*[8]float32)(dst[:]))
	a1.StoreArray((*[8]float32)(dst[8:]))
	b1.Permute(reverse).StoreArray((*[8]float32)(dst[17:]))
	b0.Permute(reverse).StoreArray(&last)
	vec.ClearUpperHalves()
	copy(dst[25:], last[:])
	dst[16] = middleSample(buffer)
}

// fixedSumsAVX2 is the AVX2 version of [fixedSums].
//
// Parameters: refer to fixedSums.
func fixedSumsAVX2(first, second *[16]int64, buffer *[bands + 512]int32) {
	for j := 0; j < 16; j += 4 {
		var a, b vec.Int64x4
		for i := range fixedParts {
			w, v := &fixedParts[i], (*[64]int32)(buffer[64*i:])
			forward := vec.LoadInt32x4(v[16+j:]).ExtendToInt64().AsInt32x8()
			backward := vec.LoadInt32x4(v[45-j:]).PermuteScalars(3, 2, 1, 0).ExtendToInt64().AsInt32x8()
			c := vec.LoadInt64x4(w[0][j:]).AsInt32x8().MulWidenEven(forward)
			d := vec.LoadInt64x4(w[1][j:]).AsInt32x8().MulWidenEven(backward)
			a = a.Add(c.Sub(d))
			c = vec.LoadInt64x4(w[2][j:]).AsInt32x8().MulWidenEven(forward)
			d = vec.LoadInt64x4(w[3][j:]).AsInt32x8().MulWidenEven(backward)
			b = b.Sub(c.Add(d))
		}
		a.Store(first[j:])
		b.Store(second[j:])
	}
	vec.ClearUpperHalves()
}

// analysisSumsAVX2 is the AVX2 version of [analysisSums].
//
// Parameters: refer to analysisSums.
func analysisSumsAVX2(sums *[64]int32, block *[512]int16) {
	for i := 0; i < 64; i += 8 {
		var sum vec.Int32x8
		for j := i; j < 512; j += 64 {
			v, w := vec.LoadInt16x8(block[j:]), vec.LoadInt16x8(analysisWindow[j:])
			sum = sum.Add(v.ExtendToInt32().Mul(w.ExtendToInt32()))
		}
		sum.Store(sums[i:])
	}
	vec.ClearUpperHalves()
}
