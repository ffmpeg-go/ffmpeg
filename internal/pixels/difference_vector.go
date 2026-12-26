// difference of two rows, with vectors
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

// Ported to Go from libavfilter/x86/scene_sad.asm and libavfilter/x86/vf_psnr.asm in FFmpeg 9.1.

//go:build goexperiment.simd && (amd64 || arm64)

package pixels

import (
	_ "simd/archsimd" // The compiler can then inline the methods of the vectors.

	"github.com/avsuite-go/ffmpeg/internal/vec"
)

func init() {
	sumByteDifferences.Add(vec.NameAVX2, sumDifferencesAVX2, vec.HasAVX2())
	sumWordDifferences.Add(vec.NameAVX2, sumWordDifferencesAVX2, vec.HasAVX2())
	sumByteSquares.Add(vec.NameAVX2, sumSquaresAVX2, vec.HasAVX2())
	sumWordSquares.Add(vec.NameAVX2, sumWordSquaresAVX2, vec.HasAVX2())
}

// sumDifferencesAVX2 is [sumDifferences] with vectors.
//
// Parameters: refer to sumDifferences.
func sumDifferencesAVX2(a, b []uint8) uint64 {
	sum := vec.BroadcastUint64x4(0)
	for len(a) >= 32 && len(b) >= 32 {
		sum = sum.Add(vec.LoadUint8x32(a).SumOf8AbsDiff(vec.LoadUint8x32(b)))
		a, b = a[32:], b[32:]
	}
	half := sum.GetLo().Add(sum.GetHi())
	if len(a) >= 16 && len(b) >= 16 { // Some callers compare small blocks.
		half = half.Add(vec.LoadUint8x16(a).SumOf8AbsDiff(vec.LoadUint8x16(b)))
		a, b = a[16:], b[16:]
	}
	total := half.GetElem(0) + half.GetElem(1)
	vec.ClearUpperHalves()
	return total + sumDifferences(a, b)
}

// sumWordDifferencesAVX2 is [sumDifferences] with vectors.
//
// Parameters: refer to sumDifferences.
func sumWordDifferencesAVX2(a, b []uint16) uint64 {
	const block = 1 << 18 // The sums of a larger block do not fit in 32 bits.
	var parts [8]uint32
	low := vec.BroadcastUint32x8(65535)
	total := uint64(0)
	for len(a) >= 16 {
		sum := vec.Uint32x8{}
		size := min(len(a), block) &^ 15
		p, q := a[:size], b[:size]
		for len(p) >= 16 && len(q) >= 16 {
			v, w := vec.LoadUint16x16(p), vec.LoadUint16x16(q)
			pairs := v.Max(w).Sub(v.Min(w)).ReshapeToUint32s()
			sum = sum.Add(pairs.And(low)).Add(pairs.ShiftAllRight(16))
			p, q = p[16:], q[16:]
		}
		sum.Store(parts[:])
		for _, v := range parts[:] { // A copy of the array is slow after an operation with vectors.
			total += uint64(v)
		}
		a, b = a[size:], b[size:]
	}
	vec.ClearUpperHalves()
	return total + sumDifferences(a, b)
}

// sumSquaresAVX2 is [sumSquares] with vectors.
//
// Parameters: refer to sumSquares.
func sumSquaresAVX2(a, b []uint8) uint64 {
	const block = 1 << 15 // The sums of a larger block do not fit in 32 bits.
	var parts [8]int32
	total := uint64(0)
	for len(a) >= 16 {
		sum := vec.BroadcastInt32x8(0)
		size := min(len(a), block) &^ 15
		p, q := a[:size], b[:size]
		for len(p) >= 16 && len(q) >= 16 {
			difference := vec.LoadUint8x16(p).ExtendToUint16().AsInt16x16().Sub(vec.LoadUint8x16(q).ExtendToUint16().AsInt16x16())
			sum = sum.Add(difference.DotProductPairs(difference))
			p, q = p[16:], q[16:]
		}
		sum.Store(parts[:])
		for _, v := range parts[:] { // A copy of the array is slow after an operation with vectors.
			total += uint64(v)
		}
		a, b = a[size:], b[size:]
	}
	vec.ClearUpperHalves()
	return total + sumSquares(a, b)
}

// sumWordSquaresAVX2 is [sumSquares] with vectors, for values with at most 15 bits.
//
// Parameters: refer to sumSquares.
func sumWordSquaresAVX2(a, b []uint16) uint64 {
	sum, low := vec.BroadcastUint64x4(0), vec.BroadcastUint64x4(1<<32-1)
	for len(a) >= 16 && len(b) >= 16 {
		difference := vec.LoadUint16x16(a).Sub(vec.LoadUint16x16(b)).BitsToInt16()
		pairs := difference.DotProductPairs(difference).ToBits().ReshapeToUint64s()
		sum = sum.Add(pairs.And(low)).Add(pairs.ShiftAllRight(32))
		a, b = a[16:], b[16:]
	}
	var parts [4]uint64
	sum.Store(parts[:])
	vec.ClearUpperHalves()
	return parts[0] + parts[1] + parts[2] + parts[3] + sumSquares(a, b)
}
