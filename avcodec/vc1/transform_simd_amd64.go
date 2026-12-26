// Vector versions of the VC-1 transforms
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

	"github.com/avsuite-go/ffmpeg/avcodec/blocks"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	hasAVX2 := archsimd.X86.AVX2()
	inverseWhole.Add("avx2", inverse8x8AVX2, hasAVX2)
	inverseWide.Add("avx2", add8x4AVX2, hasAVX2)
	inverseTall.Add("avx2", add4x8AVX2, hasAVX2)
	inverseSmall.Add("avx2", add4x4AVX2, hasAVX2)
	writeSigned.Add("avx2", writeSignedAVX2, hasAVX2)
}

// product adds the products of two vectors with two constants. The results have 32 bits.
//
// Parameters:
//   - a, b: the vectors.
//   - factorA, factorB: the constants.
func product(a, b archsimd.Int16x8, factorA, factorB int32) archsimd.Int32x8 {
	pairs := archsimd.Int16x16{}.SetLo(a.InterleaveLo(b)).SetHi(a.InterleaveHi(b))
	return pairs.DotProductPairs(archsimd.BroadcastInt32x8(factorA&0xFFFF | factorB<<16).AsInt16x16())
}

// endTransform removes the additional bits of the products. The results keep only their lower 16 bits, as in the plain code.
//
// Parameters:
//   - v: the values.
//   - isLast: true for the second transform.
func endTransform(v archsimd.Int32x8, isLast bool) archsimd.Int16x8 {
	if isLast {
		v = v.ShiftAllLeft(16 - secondShift).ShiftAllRight(16)
	} else {
		v = v.ShiftAllLeft(16 - firstShift).ShiftAllRight(16)
	}
	return v.GetLo().SaturateToInt16Concat(v.GetHi())
}

// rounds returns the numbers to add before endTransform: for the first and for the last results of a transform.
//
// Parameters:
//   - isLast: refer to endTransform.
func rounds(isLast bool) (first, last archsimd.Int32x8) {
	if isLast {
		return archsimd.BroadcastInt32x8(secondRound), archsimd.BroadcastInt32x8(secondRound + 1)
	}
	return archsimd.BroadcastInt32x8(firstRound), archsimd.BroadcastInt32x8(firstRound)
}

// inverseEight does the same as [line8.inverse] for all columns.
//
// Parameters:
//   - r: the rows.
//   - isLast: refer to endTransform.
func inverseEight(r *pixels.WordRows, isLast bool) {
	first, last := rounds(isLast)
	t1, t2 := product(r[0], r[4], 12, 12), product(r[0], r[4], 12, -12)
	t3, t4 := product(r[2], r[6], 16, 6), product(r[2], r[6], 6, -16)
	e := product(r[1], r[3], 16, 15).Add(product(r[5], r[7], 9, 4))
	f := product(r[1], r[3], 15, -4).Add(product(r[5], r[7], -16, -9))
	g := product(r[1], r[3], 9, -16).Add(product(r[5], r[7], 4, 15))
	h := product(r[1], r[3], 4, -9).Add(product(r[5], r[7], 15, -16))
	a, b, c, d := t1.Add(t3), t2.Add(t4), t2.Sub(t4), t1.Sub(t3)
	r[0], r[7] = endTransform(a.Add(e).Add(first), isLast), endTransform(a.Sub(e).Add(last), isLast)
	r[1], r[6] = endTransform(b.Add(f).Add(first), isLast), endTransform(b.Sub(f).Add(last), isLast)
	r[2], r[5] = endTransform(c.Add(g).Add(first), isLast), endTransform(c.Sub(g).Add(last), isLast)
	r[3], r[4] = endTransform(d.Add(h).Add(first), isLast), endTransform(d.Sub(h).Add(last), isLast)
}

// inverseFour does the same as [inverse4] for all columns.
//
// Parameters:
//   - r: the rows. Only the first four are important.
//   - isLast: refer to endTransform.
func inverseFour(r *pixels.WordRows, isLast bool) {
	round, _ := rounds(isLast)
	t1, t2 := product(r[0], r[2], 17, 17).Add(round), product(r[0], r[2], 17, -17).Add(round)
	t3, t4 := product(r[1], r[3], 22, 10), product(r[1], r[3], -10, 22)
	r[0], r[1] = endTransform(t1.Add(t3), isLast), endTransform(t2.Sub(t4), isLast)
	r[2], r[3] = endTransform(t2.Add(t4), isLast), endTransform(t1.Sub(t3), isLast)
}

// inverse8x8AVX2 is [inverse8x8] with vectors.
//
// Parameters: refer to inverse8x8.
func inverse8x8AVX2(b *blocks.Block) {
	var r pixels.WordRows
	for i := range r {
		r[i] = archsimd.LoadInt16x8(b[8*i:])
	}
	inverseEight(&r, false)
	r.Transpose()
	inverseEight(&r, true)
	for i := range r {
		r[i].Store(b[8*i:])
	}
	archsimd.ClearAVXUpperBits()
}

// addRows adds the first rows to pixels.
//
// Parameters:
//   - dst, stride: the pixels.
//   - r: the rows.
//   - count: the number of rows. It is even.
func addRows(dst []byte, stride int, r *pixels.WordRows, count int) {
	out := pixels.NewView(dst, stride, 8, count)
	for y := 0; y < count; y += 2 {
		v := out.LoadPair8(y*stride, (y+1)*stride).ExtendToUint16().AsInt16x16()
		v = v.AddSaturated(archsimd.Int16x16{}.SetLo(r[y]).SetHi(r[y+1]))
		out.StorePair8(y*stride, (y+1)*stride, pixels.LimitToBytes(v))
	}
}

// addNarrowRows is addRows for rows with four pixels.
//
// Parameters: refer to addRows.
func addNarrowRows(dst []byte, stride int, r *pixels.WordRows, count int) {
	out := pixels.NewView(dst, stride, 4, count)
	for y := range count {
		v := out.Load4(y * stride).ExtendLo8ToUint16().AsInt16x8().AddSaturated(r[y])
		v = v.Max(archsimd.Int16x8{}).Min(archsimd.BroadcastInt16x8(255))
		out.Store4(y*stride, v.AsUint8x16().PermuteOrZero(archsimd.LoadInt8x16Array(&pixels.LowBytes)))
	}
}

// add8x4AVX2 is [add8x4] with vectors.
//
// Parameters: refer to add8x4.
func add8x4AVX2(dst []byte, stride int, b []int16) {
	var r pixels.WordRows
	pixels.PrepareSmallVectors()
	for i := range 4 {
		r[i] = archsimd.LoadInt16x8(b[8*i:])
	}
	r.Transpose()
	inverseEight(&r, false)
	r.Transpose()
	inverseFour(&r, true)
	addRows(dst, stride, &r, 4)
	archsimd.ClearAVXUpperBits()
}

// loadNarrow reads the first four coefficients of rows, and exchanges the rows and the columns.
//
// Parameters:
//   - r: gets the coefficients.
//   - b: the coefficients. The distance between two rows is eight.
//   - count: the number of rows.
func loadNarrow(r *pixels.WordRows, b []int16, count int) {
	in := pixels.NewView(avutil.Bytes(b), 16, 8, count)
	for i := range count {
		r[i] = in.Load8(16 * i).AsInt16x8()
	}
	r.Transpose()
}

// add4x8AVX2 is [add4x8] with vectors.
//
// Parameters: refer to add4x8.
func add4x8AVX2(dst []byte, stride int, b []int16) {
	var r pixels.WordRows
	pixels.PrepareSmallVectors()
	loadNarrow(&r, b, 8)
	inverseFour(&r, false)
	r.Transpose()
	inverseEight(&r, true)
	addNarrowRows(dst, stride, &r, 8)
	archsimd.ClearAVXUpperBits()
}

// add4x4AVX2 is [add4x4] with vectors.
//
// Parameters: refer to add4x4.
func add4x4AVX2(dst []byte, stride int, b []int16) {
	var r pixels.WordRows
	pixels.PrepareSmallVectors()
	loadNarrow(&r, b, 4)
	inverseFour(&r, false)
	r.Transpose()
	inverseFour(&r, true)
	addNarrowRows(dst, stride, &r, 4)
	archsimd.ClearAVXUpperBits()
}

// writeSignedAVX2 is [writeSignedPixels] with vectors.
//
// Parameters: refer to writeSignedPixels.
func writeSignedAVX2(dst []byte, stride int, b *blocks.Block) {
	out, middle := pixels.NewView(dst, stride, 8, 8), archsimd.BroadcastInt16x16(128)
	for y := 0; y < 8; y += 2 {
		v := archsimd.LoadInt16x16(b[y*8:]).AddSaturated(middle)
		out.StorePair8(y*stride, (y+1)*stride, pixels.LimitToBytes(v))
	}
	archsimd.ClearAVXUpperBits()
}
