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

//go:build goexperiment.simd

package pixels

import "simd/archsimd"

func init() {
	sumByteDifferences.Add("avx2", sumDifferencesAVX2, archsimd.X86.AVX2())
	sumWordDifferences.Add("avx2", sumWordDifferencesAVX2, archsimd.X86.AVX2())
	sumByteSquares.Add("avx2", sumSquaresAVX2, archsimd.X86.AVX2())
	sumWordSquares.Add("avx2", sumWordSquaresAVX2, archsimd.X86.AVX2())
}

// sumDifferencesAVX2 is [sumDifferences] with vectors.
//
// Parameters: refer to sumDifferences.
func sumDifferencesAVX2(a, b []uint8) uint64 {
	sum := archsimd.Uint64x4{}
	for len(a) >= 32 && len(b) >= 32 {
		sum = sum.Add(archsimd.LoadUint8x32(a).SumOf8AbsDiff(archsimd.LoadUint8x32(b)))
		a, b = a[32:], b[32:]
	}
	half := sum.GetLo().Add(sum.GetHi())
	if len(a) >= 16 && len(b) >= 16 { // Some callers compare small blocks.
		half = half.Add(archsimd.LoadUint8x16(a).SumOf8AbsDiff(archsimd.LoadUint8x16(b)))
		a, b = a[16:], b[16:]
	}
	total := half.GetElem(0) + half.GetElem(1)
	archsimd.ClearAVXUpperBits()
	return total + sumDifferences(a, b)
}

// sumWordDifferencesAVX2 is [sumDifferences] with vectors.
//
// Parameters: refer to sumDifferences.
func sumWordDifferencesAVX2(a, b []uint16) uint64 {
	const block = 1 << 18 // The sums of a larger block do not fit in 32 bits.
	var parts [8]uint32
	low := archsimd.BroadcastUint32x8(65535)
	total := uint64(0)
	for len(a) >= 16 {
		sum := archsimd.Uint32x8{}
		size := min(len(a), block) &^ 15
		p, q := a[:size], b[:size]
		for len(p) >= 16 && len(q) >= 16 {
			v, w := archsimd.LoadUint16x16(p), archsimd.LoadUint16x16(q)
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
	archsimd.ClearAVXUpperBits()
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
		sum := archsimd.Int32x8{}
		size := min(len(a), block) &^ 15
		p, q := a[:size], b[:size]
		for len(p) >= 16 && len(q) >= 16 {
			difference := archsimd.LoadUint8x16(p).ExtendToUint16().AsInt16x16().Sub(archsimd.LoadUint8x16(q).ExtendToUint16().AsInt16x16())
			sum = sum.Add(difference.DotProductPairs(difference))
			p, q = p[16:], q[16:]
		}
		sum.Store(parts[:])
		for _, v := range parts[:] { // A copy of the array is slow after an operation with vectors.
			total += uint64(v)
		}
		a, b = a[size:], b[size:]
	}
	archsimd.ClearAVXUpperBits()
	return total + sumSquares(a, b)
}

// sumWordSquaresAVX2 is [sumSquares] with vectors, for values with at most 15 bits.
//
// Parameters: refer to sumSquares.
func sumWordSquaresAVX2(a, b []uint16) uint64 {
	sum, low := archsimd.Uint64x4{}, archsimd.BroadcastUint64x4(1<<32-1)
	for len(a) >= 16 && len(b) >= 16 {
		difference := archsimd.LoadUint16x16(a).Sub(archsimd.LoadUint16x16(b)).BitsToInt16()
		pairs := difference.DotProductPairs(difference).ToBits().ReshapeToUint64s()
		sum = sum.Add(pairs.And(low)).Add(pairs.ShiftAllRight(32))
		a, b = a[16:], b[16:]
	}
	var parts [4]uint64
	sum.Store(parts[:])
	archsimd.ClearAVXUpperBits()
	return parts[0] + parts[1] + parts[2] + parts[3] + sumSquares(a, b)
}
