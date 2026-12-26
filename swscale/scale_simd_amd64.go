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
	"github.com/avsuite-go/ffmpeg/internal/pixels"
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
	mixBytes.Add("avx2", mixBytesAVX2, supported)
	packWords.Add("avx2", packWordsAVX2, supported)
	sumColors.Add("avx2", sumColorsAVX2, supported)
	addAssembly() // This is last, because the assembly code is the fastest.
}

// scaleBytesAVX2 is [scaleLine] with vectors.
//
// Parameters: refer to [scaleLine].
func scaleBytesAVX2(dst []int16, src []uint8, bank *filterBank, shift int) {
	if bank.same {
		scaleSameAVX2(dst, src, bank, shift, func(at int) archsimd.Uint16x16 {
			return archsimd.LoadUint8x16(src[at:]).ExtendToUint16()
		})
		return
	}
	if len(bank.short) > 0 {
		scaleShortAVX2(dst, src, bank, shift)
		return
	}
	if bank.size <= vectorSize {
		scaleEightAVX2(dst, src, bank, shift)
		return
	}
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

// scaleSameAVX2 is [scaleLine] for a row that keeps its width.
//
// Parameters:
//   - dst, src, bank, shift: refer to scaleLine.
//   - load: reads 16 samples from a position.
func scaleSameAVX2[S sample](dst []int16, src []S, bank *filterBank, shift int, load func(at int) archsimd.Uint16x16) {
	shifts, factor := archsimd.BroadcastUint32x8(uint32(shift)), archsimd.BroadcastInt32x8(int32(bank.coefficients[0]))
	zero, done := archsimd.BroadcastInt16x16(0), 0
	for ; done+16 <= len(dst); done += 16 {
		v := load(done).BitsToInt16()
		low := v.InterleaveLoGrouped(zero).AsInt32x8().Mul(factor).ShiftRight(shifts)
		high := v.InterleaveHiGrouped(zero).AsInt32x8().Mul(factor).ShiftRight(shifts)
		low.SaturateToInt16ConcatGrouped(high).StoreArray((*[16]int16)(dst[done:]))
	}
	archsimd.ClearAVXUpperBits()
	scaleRemainder(dst, src, bank, shift, done)
}

// scaleShortAVX2 is [scaleLine] for filters with [shortSize] coefficients.
//
// Parameters: refer to scaleLine.
func scaleShortAVX2(dst []int16, src []uint8, bank *filterBank, shift int) {
	shifts := archsimd.BroadcastUint32x8(uint32(shift))
	done := 0
	for end := bank.groupsBefore(len(dst), len(src)-shortSize) &^ 7; done < end; done += 8 {
		p := (*[8]int32)(bank.positions[done:])
		// sums returns the four parts of two sums in each half.
		sums := func(i int) archsimd.Int32x8 {
			four := archsimd.BroadcastUint32x4(binary.LittleEndian.Uint32(src[p[i]:])).
				SetElem(1, binary.LittleEndian.Uint32(src[p[i+1]:])).
				SetElem(2, binary.LittleEndian.Uint32(src[p[i+2]:])).
				SetElem(3, binary.LittleEndian.Uint32(src[p[i+3]:]))
			filters := archsimd.LoadInt16x16(bank.short[(done+i)*shortSize:])
			return four.AsUint8x16().ExtendToUint16().BitsToInt16().DotProductPairs(filters)
		}
		// The addition gives the samples 0, 1, 4, 5, 2, 3, 6, 7.
		v := sums(0).ConcatAddPairsGrouped(sums(4)).ShiftRight(shifts)
		a, b := v.GetLo().ToBits().AsUint64x2(), v.GetHi().ToBits().AsUint64x2()
		words := a.InterleaveLo(b).AsInt32x4().SaturateToInt16Concat(a.InterleaveHi(b).AsInt32x4())
		words.StoreArray((*[8]int16)(dst[done:]))
	}
	archsimd.ClearAVXUpperBits()
	scaleRemainder(dst, src, bank, shift, done)
}

// scaleEightAVX2 is [scaleLine] for filters with eight coefficients.
//
// Parameters: refer to scaleLine.
func scaleEightAVX2(dst []int16, src []uint8, bank *filterBank, shift int) {
	shifts := archsimd.BroadcastUint32x4(uint32(shift))
	done := 0
	for end := bank.groupsBefore(len(dst), len(src)-vectorSize); done < end; done += 4 {
		p := (*[4]int32)(bank.positions[done:])
		// sums returns the four parts of a sum in each half.
		sums := func(i int) archsimd.Int32x8 {
			two := archsimd.BroadcastUint64x2(binary.LittleEndian.Uint64(src[p[i]:])).
				SetElem(1, binary.LittleEndian.Uint64(src[p[i+1]:]))
			filters := archsimd.LoadInt16x16(bank.padded[(done+i)*vectorSize:])
			return two.AsUint8x16().ExtendToUint16().BitsToInt16().DotProductPairs(filters)
		}
		pairs := sums(0).ConcatAddPairsGrouped(sums(2)) // Two parts of the sums 0 and 2, and then of the sums 1 and 3.
		even, odd := pairs.GetLo(), pairs.GetHi()
		v := even.ConcatAddPairs(odd) // The samples 0, 2, 1, 3.
		storeWords(dst[done:], v.InterleaveLo(v.AsUint64x2().InterleaveHi(v.AsUint64x2()).AsInt32x4()).ShiftRight(shifts))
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
	if bank.same {
		scaleSameAVX2(dst, src, bank, shift, func(at int) archsimd.Uint16x16 { return archsimd.LoadUint16x16(src[at:]) })
		return
	}
	if shift < 15 { // The samples have 15 bits or less.
		scaleSmallWordsAVX2(dst, src, bank, shift)
		return
	}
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

// scaleSmallWordsAVX2 is [scaleLine] for samples that have 15 bits or less.
//
// Parameters: refer to scaleLine.
func scaleSmallWordsAVX2(dst []int16, src []uint16, bank *filterBank, shift int) {
	shifts := archsimd.BroadcastUint32x4(uint32(shift))
	size := bank.paddedSize()
	done, filters := 0, bank.padded
	for end := bank.groupsBefore(len(dst), len(src)); done < end; done += 4 {
		p, f := (*[4]int32)(bank.positions[done:]), filters[done*size:][:4*size]
		// sum returns the four parts of a sum.
		sum := func(i int) (total archsimd.Int32x4) {
			for j := 0; j < size; j += vectorSize {
				v := archsimd.LoadUint16x8(src[int(p[i])+j:]).BitsToInt16()
				total = total.Add(v.DotProductPairs(archsimd.LoadInt16x8(f[i*size+j:])))
			}
			return total
		}
		storeWords(dst[done:], sum(0).ConcatAddPairs(sum(1)).ConcatAddPairs(sum(2).ConcatAddPairs(sum(3))).ShiftRight(shifts))
	}
	archsimd.ClearAVXUpperBits()
	scaleRemainder(dst, src, bank, shift, done)
}

// packWordsAVX2 is [packWordsPlain] with vectors.
//
// Parameters: refer to [packWords].
func packWordsAVX2(dst []byte, values []int32, shift, most int) {
	shifts := archsimd.BroadcastUint32x4(uint32(shift))
	largest := archsimd.BroadcastUint16x8(uint16(most))
	done := 0
	for ; done+vectorSize <= len(values); done += vectorSize {
		low := archsimd.LoadInt32x4(values[done:]).ShiftRight(shifts)
		high := archsimd.LoadInt32x4(values[done+4:]).ShiftRight(shifts)
		low.SaturateToUint16Concat(high).Min(largest).AsUint8x16().StoreArray((*[16]uint8)(dst[2*done:]))
	}
	packWordsPlain(dst[2*done:], values[done:], shift, most)
}

// sumColorsAVX2 is [sumColorsPlain] with vectors.
//
// Parameters: refer to sumColorsPlain.
func sumColorsAVX2(dst []uint16, src []byte, f *packedRGB, c colorSum) {
	// The orders make a 32-bit value with red and green, and one with blue, for each of four pixels.
	var first, second [32]int8
	for i := range 32 {
		first[i], second[i] = -1, -1
	}
	for i := range 8 {
		at := i % 4 * f.step
		first[4*i], first[4*i+2] = int8(at+f.offsets[0]), int8(at+f.offsets[1])
		second[4*i] = int8(at + f.offsets[2])
	}
	order1, order2 := archsimd.LoadInt8x32Array(&first), archsimd.LoadInt8x32Array(&second)
	pair1 := archsimd.BroadcastInt32x8(c.factors[0]&0xFFFF | c.factors[1]<<16).AsInt16x16()
	pair2 := archsimd.BroadcastInt32x8(c.factors[2] & 0xFFFF).AsInt16x16()
	round, shifts := archsimd.BroadcastInt32x8(c.round), archsimd.BroadcastUint32x8(uint32(c.shift))
	size := 8 // The number of pixels for eight samples.
	if c.half {
		size = 16
	}
	// colors returns red and green, and then blue, of two groups of four pixels. The first group is for the first four samples.
	colors := func(at int) (a, b archsimd.Int32x8) {
		v := archsimd.BroadcastUint8x32(0).SetLo(archsimd.LoadUint8x16(src[at:])).SetHi(archsimd.LoadUint8x16(src[at+size/2*f.step:]))
		return v.PermuteOrZeroGrouped(order1).AsInt32x8(), v.PermuteOrZeroGrouped(order2).AsInt32x8()
	}
	done, at := 0, 0
	for ; done+8 <= len(dst) && at+(size-4)*f.step+16 <= len(src); done += 8 {
		a, b := colors(at)
		if c.half { // Add the colors of each pair of pixels.
			a2, b2 := colors(at + 4*f.step)
			a, b = a.ConcatAddPairsGrouped(a2), b.ConcatAddPairsGrouped(b2)
		}
		at += size * f.step
		v := a.AsInt16x16().DotProductPairs(pair1).Add(b.AsInt16x16().DotProductPairs(pair2)).Add(round)
		v = v.ShiftRight(shifts)
		v.GetLo().SaturateToUint16Concat(v.GetHi()).StoreArray((*[8]uint16)(dst[done:]))
	}
	archsimd.ClearAVXUpperBits()
	sumColorsPlain(dst[done:], src[at:], f, c)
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
	mixPlain(dst[width:], rowsFrom(lines, width), filter, bias, shift)
}

// rowsFrom returns the parts of rows from a position.
//
// Parameters:
//   - lines: the rows.
//   - x: the position.
func rowsFrom(lines [][]int16, x int) [][]int16 {
	rest := make([][]int16, len(lines))
	for i := range rest {
		rest[i] = lines[i][x:]
	}
	return rest
}

// mixBytesAVX2 is [mixBytesPlain] with vectors.
//
// Parameters: refer to [mixBytes].
func mixBytesAVX2(dst []byte, lines [][]int16, filter []int16, bias *[8]int32, shift int) {
	const group = 2 * vectorSize
	width := len(dst) &^ (group - 1)
	shifts, zero := archsimd.BroadcastUint32x8(uint32(shift)), archsimd.BroadcastInt16x16(0)
	low := archsimd.LoadInt32x4Array((*[4]int32)(bias[:]))
	high := archsimd.LoadInt32x4Array((*[4]int32)(bias[4:]))
	firstLow, firstHigh := zero.AsInt32x8().SetLo(low).SetHi(low), zero.AsInt32x8().SetLo(high).SetHi(high)
	for x := 0; x < width; x += group {
		a, b := firstLow, firstHigh
		for i := 0; i < len(filter); i += 2 {
			row, below, scale := archsimd.LoadInt16x16(lines[i][x:]), zero, int32(filter[i])&0xFFFF
			if i+1 < len(filter) {
				below, scale = archsimd.LoadInt16x16(lines[i+1][x:]), scale|int32(filter[i+1])<<16
			}
			pair := archsimd.BroadcastInt32x8(scale).AsInt16x16()
			a = a.Add(row.InterleaveLoGrouped(below).DotProductPairs(pair))
			b = b.Add(row.InterleaveHiGrouped(below).DotProductPairs(pair))
		}
		words := a.ShiftRight(shifts).SaturateToInt16ConcatGrouped(b.ShiftRight(shifts))
		pixels.LimitToBytes(words).StoreArray((*[group]uint8)(dst[x:]))
	}
	archsimd.ClearAVXUpperBits()
	mixBytesPlain(dst[width:], rowsFrom(lines, width), filter, bias, shift)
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
