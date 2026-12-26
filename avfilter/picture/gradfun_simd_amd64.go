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

// Ported to Go from libavfilter/x86/vf_gradfun.asm in FFmpeg 9.1.

//go:build goexperiment.simd

package picture

import "simd/archsimd"

func init() {
	addBlocks.Add("avx2", addBlocksAVX2, archsimd.X86.AVX2())
	fixGradient.Add("avx2", fixGradientAVX2, archsimd.X86.AVX2())
}

// addBlocksAVX2 is [addBlocksPlain] with vectors.
//
// Parameters: refer to addBlocksPlain.
func addBlocksAVX2(change, sums, above []uint16, first, second []uint8) {
	ones := archsimd.BroadcastInt8x32(1)
	for len(change) >= 16 && len(sums) >= 16 && len(above) >= 16 && len(first) >= 32 && len(second) >= 32 {
		blocks := archsimd.LoadUint8x32(first).DotProductPairsSaturated(ones).Add(archsimd.LoadUint8x32(second).DotProductPairsSaturated(ones))
		sum := archsimd.LoadUint16x16(above).Add(blocks.AsUint16x16())
		sum.Sub(archsimd.LoadUint16x16(sums)).Store(change)
		sum.Store(sums)
		change, sums, above, first, second = change[16:], sums[16:], above[16:], first[32:], second[32:]
	}
	archsimd.ClearAVXUpperBits()
	addBlocksPlain(change, sums, above, first, second)
}

// fixGradientAVX2 is [fixGradientPlain] with vectors.
//
// Parameters: refer to fixGradientPlain.
func fixGradientAVX2(row []uint8, mean []uint16, pattern *[8]uint16, threshold int32) {
	half := archsimd.LoadUint16x8(pattern[:])
	dither := archsimd.Uint16x16{}.SetLo(half).SetHi(half).AsInt16x16()
	factor, top, zero := archsimd.BroadcastUint16x16(uint16(threshold)), archsimd.BroadcastInt16x16(127), archsimd.Int16x16{}
	for len(row) >= 16 && len(mean) >= 8 {
		narrow := archsimd.LoadUint16x8(mean)
		wide := archsimd.Uint16x16{}.SetLo(narrow.InterleaveLo(narrow)).SetHi(narrow.InterleaveHi(narrow)).AsInt16x16()
		value := archsimd.LoadUint8x16(row).ExtendToUint16().ShiftAllLeft(7).AsInt16x16()
		difference := wide.Sub(value)
		weight := top.Sub(difference.Abs().AsUint16x16().MulHigh(factor).AsInt16x16()).Max(zero)
		// If the weight is not 0, two times the difference fits in 16 bits, because the threshold is 512 or more.
		change := weight.Mul(weight).ShiftAllLeft(1).MulHigh(difference.ShiftAllLeft(1))
		result := value.Add(change).Add(dither).ShiftAllRight(7).Max(zero).AsUint16x16() // The values are smaller than 256.
		lowBytes(result.GetLo(), result.GetHi()).Store(row)
		row, mean = row[16:], mean[8:]
	}
	archsimd.ClearAVXUpperBits()
	fixGradientPlain(row, mean, pattern, threshold)
}
