// Vector versions of the interpolation in VC-1
// Copyright (c) 2011 Mashiat Sarker Shakkhar
// Copyright (c) 2006-2007 Konstantin Shishkov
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

// Ported to Go from libavcodec/vc1dsp.c in FFmpeg 9.1.

//go:build goexperiment.simd

package vc1

import (
	"simd/archsimd"

	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	hasAVX2 := archsimd.X86.AVX2()
	for average := range 2 {
		isAverage := average != 0
		longMoves[average][0].Add("avx2", func(dst, src []byte, stride, x, y, down int) {
			moveLongAVX2(dst, src, stride, 16, x, y, down, isAverage)
			moveLongAVX2(dst[8:], src[8:], stride, 16, x, y, down, isAverage)
			archsimd.ClearAVXUpperBits()
		}, hasAVX2)
		longMoves[average][1].Add("avx2", func(dst, src []byte, stride, x, y, down int) {
			moveLongAVX2(dst, src, stride, 8, x, y, down, isAverage)
			archsimd.ClearAVXUpperBits()
		}, hasAVX2)
		chromaMoves[average][0].Add("avx2", func(dst, src []byte, stride, x, y, round int) {
			moveChromaAVX2(dst, src, stride, x, y, round, isAverage)
		}, hasAVX2)
		chromaMoves[average][1].Add("avx2", func(dst, src []byte, stride, x, y, round int) {
			moveSmallChromaAVX2(dst, src, stride, x, y, round, isAverage)
		}, hasAVX2)
	}
}

// wordTaps has the taps of a filter for 16 pixels.
type wordTaps struct{ a, b, c, d archsimd.Int16x16 }

// newWordTaps returns the vectors for a filter.
//
// Parameters:
//   - t: the filter.
func newWordTaps(t *taps) wordTaps {
	return wordTaps{
		archsimd.BroadcastInt16x16(int16(t.a)), archsimd.BroadcastInt16x16(int16(t.b)),
		archsimd.BroadcastInt16x16(int16(t.c)), archsimd.BroadcastInt16x16(int16(t.d)),
	}
}

// filter returns the sums of the products.
//
// Parameters:
//   - a, b, c, d: the pixels for each tap.
func (t *wordTaps) filter(a, b, c, d archsimd.Int16x16) archsimd.Int16x16 {
	return a.Mul(t.a).Add(b.Mul(t.b)).Add(c.Mul(t.c)).Add(d.Mul(t.d))
}

// shiftWords moves the bits of numbers to the right. The number of bits must be constant in the instruction, because the compiler
// moves a variable to a vector with a slow instruction.
//
// Parameters:
//   - v: the numbers.
//   - shift: one of the values that moveLong uses.
func shiftWords(v archsimd.Int16x16, shift int) archsimd.Int16x16 {
	switch shift {
	case 1:
		return v.ShiftAllRight(1)
	case 3:
		return v.ShiftAllRight(3)
	case 4:
		return v.ShiftAllRight(4)
	case 5:
		return v.ShiftAllRight(5)
	}
	return v.ShiftAllRight(6)
}

// moveLongAVX2 is [moveLong] with vectors, for 8 columns. It calculates two rows at the same time.
//
// Parameters:
//   - dst, src, stride, x, y, down, average: refer to moveLong.
//   - height: the number of rows. It is even.
func moveLongAVX2(dst, src []byte, stride, height, x, y, down int, average bool) {
	across, along := &longTaps[x], &longTaps[y]
	acrossTaps, alongTaps := newWordTaps(across), newWordTaps(along)
	out, in := pixels.NewView(dst, stride, 8, height), pixels.NewView(src, stride, 8+3, height+3)
	if y == 0 {
		in = pixels.NewView(src[stride:], stride, 8+3, height)
	}
	// load returns the pixels of two rows as words.
	load := func(at int) archsimd.Int16x16 { return in.LoadPair8(at, at+stride).ExtendToUint16().AsInt16x16() }
	first, shift := 0, along.shift
	switch {
	case x != 0 && y != 0:
		shift = (across.part + along.part) / 2
	case y != 0:
		first = 1
	}
	firstRound := archsimd.BroadcastInt16x16(int16(1<<shift>>1 - 1 + down))
	if y == 0 {
		shift = across.shift
		firstRound = archsimd.BroadcastInt16x16(int16(1<<shift>>1 - down))
	}
	// The sum after the second filter is from -9180 to 41820. A bias makes it positive, and then it fits in 16 bits.
	const bias, lastShift = 1 << 14, 7
	lastRound := archsimd.BroadcastInt16x16(int16(bias + 64 - down))
	for row := range height / 2 {
		at := 2*row*stride + first
		var v archsimd.Int16x16
		if y == 0 {
			v = shiftWords(acrossTaps.filter(load(at), load(at+1), load(at+2), load(at+3)).Add(firstRound), shift)
		} else {
			v = alongTaps.filter(load(at), load(at+stride), load(at+2*stride), load(at+3*stride))
			v = shiftWords(v.Add(firstRound), shift)
		}
		if x != 0 && y != 0 {
			// The columns from 3 to 10 give the last tap. Together with v, they also give the columns between them.
			w := alongTaps.filter(load(at+3), load(at+stride+3), load(at+2*stride+3), load(at+3*stride+3))
			w = shiftWords(w.Add(firstRound), shift)
			next := archsimd.Uint8x32{}.ConcatShiftBytesRightGrouped(w.AsUint8x32(), 10)
			v1 := next.ConcatShiftBytesRightGrouped(v.AsUint8x32(), 2).AsInt16x16()
			v2 := next.ConcatShiftBytesRightGrouped(v.AsUint8x32(), 4).AsInt16x16()
			sum := acrossTaps.filter(v, v1, v2, w).Add(lastRound).AsUint16x16().ShiftAllRight(lastShift).AsInt16x16()
			v = sum.Sub(archsimd.BroadcastInt16x16(bias >> lastShift))
		}
		at = 2 * row * stride
		result := pixels.LimitToBytes(v)
		if average {
			result = result.Average(out.LoadPair8(at, at+stride))
		}
		out.StorePair8(at, at+stride, result)
	}
}

// moveChromaAVX2 is [moveChroma] with vectors, for 8 columns. It calculates two rows at the same time.
//
// Parameters: refer to moveChroma.
func moveChromaAVX2(dst, src []byte, stride, x, y, round int, average bool) {
	const size = 8
	out, in := pixels.NewView(dst, stride, size, size), pixels.NewView(src, stride, size+1, size+1)
	factor := func(v int) archsimd.Uint16x16 { return archsimd.BroadcastUint16x16(uint16(v)) }
	load := func(at int) archsimd.Uint16x16 { return in.LoadPair8(at, at+stride).ExtendToUint16() }
	a, b, c, d, add := factor((8-x)*(8-y)), factor(x*(8-y)), factor((8-x)*y), factor(x*y), factor(round)
	for row := 0; row < size; row += 2 {
		at := row * stride
		sum := load(at).Mul(a).Add(load(at + 1).Mul(b)).Add(load(at + stride).Mul(c)).Add(load(at + stride + 1).Mul(d))
		result := pixels.ToBytes(sum.Add(add).ShiftAllRight(6))
		if average {
			result = result.Average(out.LoadPair8(at, at+stride))
		}
		out.StorePair8(at, at+stride, result)
	}
	archsimd.ClearAVXUpperBits()
}

// moveSmallChromaAVX2 is moveChroma with vectors, for 4 columns.
//
// Parameters: refer to moveChroma.
func moveSmallChromaAVX2(dst, src []byte, stride, x, y, round int, average bool) {
	const size = 4
	pixels.PrepareSmallVectors()
	out, in := pixels.NewView(dst, stride, size, size), pixels.NewView(src, stride, size+1, size+1)
	factor := func(v int) archsimd.Uint16x8 { return archsimd.BroadcastUint16x8(uint16(v)) }
	load := func(at int) archsimd.Uint16x8 { return in.Load4(at).ExtendLo8ToUint16() }
	a, b, c, d, add := factor((8-x)*(8-y)), factor(x*(8-y)), factor((8-x)*y), factor(x*y), factor(round)
	for row := range size {
		at := row * stride
		sum := load(at).Mul(a).Add(load(at + 1).Mul(b)).Add(load(at + stride).Mul(c)).Add(load(at + stride + 1).Mul(d))
		result := sum.Add(add).ShiftAllRight(6).AsUint8x16().PermuteOrZero(archsimd.LoadInt8x16Array(&pixels.LowBytes))
		if average {
			result = result.Average(out.Load4(at))
		}
		out.Store4(at, result)
	}
}
