// accelerated scaling
// Copyright (C) 2001-2012 Michael Niedermayer <michaelni@gmx.at>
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

// The functions in this file replace functions that come from libswscale in FFmpeg 9.1.

//go:build goexperiment.simd

package swscale

import (
	"encoding/binary"
	"simd/archsimd"

	"github.com/avsuite-go/ffmpeg/avutil"
)

// The functions in this file join products and change the size of the samples. The portable vector package cannot do
// that, so they use the package for AMD64.
//
// The shifts use a vector for the number of bits. A shift with a variable causes a slow change between the SSE and AVX
// instructions for each vector.

func init() {
	supported := archsimd.X86.AVX2()
	scaleBytes.Add("avx2", scaleBytesAVX2, supported)
	scaleWords.Add("avx2", scaleWordsAVX2, supported)
	mixWords.Add("avx2", mixWordsAVX2, supported)
	packBytes.Add("avx2", packBytesAVX2, supported)
}

// scaleBytesAVX2 is [scaleLine] with vectors.
//
// Parameters: refer to [scaleLine].
func scaleBytesAVX2(dst []int16, src []uint8, bank *filterBank, shift int) {
	shifts := archsimd.BroadcastUint32x4(uint32(shift))
	size := bank.paddedSize()
	done, filters := 0, bank.padded
	// The function loads 16 bytes to use 8 of them, so it must stop before the end of the row.
	for end := bank.groupsBefore(len(dst), len(src)-vectorSize); done < end; done += 4 {
		p, f := bank.positions[done:done+4], filters[done*size:][:4*size]
		a, b := sumBytes(src[p[0]:], f[:size]), sumBytes(src[p[1]:], f[size:2*size])
		c, d := sumBytes(src[p[2]:], f[2*size:3*size]), sumBytes(src[p[3]:], f[3*size:])
		storeWords(dst[done:], a.ConcatAddPairs(b).ConcatAddPairs(c.ConcatAddPairs(d)).ShiftRight(shifts))
	}
	archsimd.ClearAVXUpperBits()
	scaleRemainder(dst, src, bank, shift, done)
}

// sumBytes returns four parts of the sum of the products.
//
// Parameters:
//   - src: the samples.
//   - filter: the coefficients.
func sumBytes(src []uint8, filter []int16) (sum archsimd.Int32x4) {
	for j := 0; j < len(filter); j += vectorSize {
		v := archsimd.LoadUint8x16(src[j:]).ExtendLo8ToUint16().BitsToInt16()
		sum = sum.Add(v.DotProductPairs(archsimd.LoadInt16x8(filter[j:])))
	}
	return sum
}

// scaleWordsAVX2 is [scaleLine] with vectors.
//
// Parameters: refer to [scaleLine].
func scaleWordsAVX2(dst []int16, src []uint16, bank *filterBank, shift int) {
	shifts := archsimd.BroadcastUint32x4(uint32(shift))
	size := bank.paddedSize()
	done, filters := 0, bank.padded
	for end := bank.groupsBefore(len(dst), len(src)); done < end; done += 4 {
		p, f := bank.positions[done:done+4], filters[done*size:][:4*size]
		a, b := sumWords(src[p[0]:], f[:size]), sumWords(src[p[1]:], f[size:2*size])
		c, d := sumWords(src[p[2]:], f[2*size:3*size]), sumWords(src[p[3]:], f[3*size:])
		pairs := a.ConcatAddPairsGrouped(b).ConcatAddPairsGrouped(c.ConcatAddPairsGrouped(d))
		storeWords(dst[done:], pairs.GetLo().Add(pairs.GetHi()).ShiftRight(shifts))
	}
	archsimd.ClearAVXUpperBits()
	scaleRemainder(dst, src, bank, shift, done)
}

// sumWords returns eight parts of the sum of the products.
//
// Parameters:
//   - src: the samples.
//   - filter: the coefficients.
func sumWords(src []uint16, filter []int16) (sum archsimd.Int32x8) {
	for j := 0; j < len(filter); j += vectorSize {
		v := archsimd.LoadUint16x8(src[j:]).ExtendToUint32().BitsToInt32()
		sum = sum.Add(v.Mul(archsimd.LoadInt16x8(filter[j:]).ExtendToInt32()))
	}
	return sum
}

// storeWords writes four values and limits them to 16 bits.
//
// Parameters:
//   - dst: the output.
//   - v: the values.
func storeWords(dst []int16, v archsimd.Int32x4) {
	binary.NativeEndian.PutUint64(avutil.Bytes(dst[:4]), v.SaturateToInt16Concat(v).AsUint64x2().GetElem(0))
}

// scaleRemainder calculates the samples at the end of a row.
//
// Parameters:
//   - dst, src, bank, shift: refer to [scaleLine].
//   - done: the number of samples that are ready.
func scaleRemainder[S sample](dst []int16, src []S, bank *filterBank, shift, done int) {
	rest := filterBank{size: bank.size, coefficients: bank.coefficients[done*bank.size:], positions: bank.positions[done:]}
	scaleLine(dst[done:], src, &rest, shift)
}

// mixWordsAVX2 is [mix] with vectors.
//
// Parameters: refer to [mix].
func mixWordsAVX2(dst []int32, lines [][]int16, filter []int16, bias *[8]int32, shift int) {
	width := len(dst) &^ (vectorSize - 1)
	shifts := archsimd.BroadcastUint32x8(uint32(shift))
	first := archsimd.LoadInt32x8Array(bias)
	even := len(filter) &^ 1
	for x := 0; x < width; x += vectorSize {
		sum := first
		for i := 0; i < even; i += 2 {
			a, b := archsimd.LoadInt16x8(lines[i][x:]), archsimd.LoadInt16x8(lines[i+1][x:])
			pair := archsimd.BroadcastInt32x8(int32(filter[i+1])<<16 | int32(filter[i])&0xFFFF).AsInt16x16()
			sum = sum.Add(archsimd.Int16x16{}.SetLo(a.InterleaveLo(b)).SetHi(a.InterleaveHi(b)).DotProductPairs(pair))
		}
		if even < len(filter) {
			v := archsimd.LoadInt16x8(lines[even][x:]).ExtendToInt32()
			sum = sum.Add(v.Mul(archsimd.BroadcastInt32x8(int32(filter[even]))))
		}
		sum.ShiftRight(shifts).Store(dst[x:])
	}
	archsimd.ClearAVXUpperBits()
	if width < len(dst) {
		rest := make([][]int16, len(lines))
		for i := range rest {
			rest[i] = lines[i][width:]
		}
		mixPlain(dst[width:], rest, filter, bias, shift)
	}
}

// packBytesAVX2 is [packPlain] with vectors.
//
// Parameters: refer to [packBytes].
func packBytesAVX2(dst []byte, values []int32, shift int) {
	shifts := archsimd.BroadcastUint32x8(uint32(shift))
	low, high := archsimd.BroadcastInt16x8(0), archsimd.BroadcastInt16x8(255)
	order := archsimd.LoadInt8x16Array(&[16]int8{0, 2, 4, 6, 8, 10, 12, 14, -1, -1, -1, -1, -1, -1, -1, -1})
	for len(values) >= vectorSize {
		v := archsimd.LoadInt32x8(values).ShiftRight(shifts)
		bytes := v.GetLo().SaturateToInt16Concat(v.GetHi()).Max(low).Min(high).AsUint8x16().PermuteOrZero(order)
		binary.LittleEndian.PutUint64(dst, bytes.AsUint64x2().GetElem(0))
		dst, values = dst[vectorSize:], values[vectorSize:]
	}
	archsimd.ClearAVXUpperBits()
	packPlain(dst, values, shift)
}
