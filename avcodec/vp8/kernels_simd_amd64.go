// VP7 and VP8 decoder: vector code
// Copyright (C) 2010 David Conrad
// Copyright (C) 2010 Ronald S. Bultje
// Copyright (C) 2014 Peter Ross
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

// Ported to Go from libavcodec/vp8dsp.c in FFmpeg 9.1.

//go:build goexperiment.simd

package vp8

import (
	"simd/archsimd"

	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	filterEdge.Add("avx2", filterEdgeAVX2, archsimd.X86.AVX2())
	addBlock8.Add("avx2", add8AVX2, archsimd.X86.AVX2())
	transforms8.add = addBlock8.Best
}

// filterEdgeAVX2 is [filterEdgePlain] with vectors.
//
// Parameters: refer to edgeFilter.
func filterEdgeAVX2(a, b []uint8, across, along int, l *limits) {
	pixels.PrepareSmallVectors()
	var v [8]archsimd.Uint8x16
	if across == 1 {
		if min(len(a), len(b)) < 7*along+16 {
			filterEdgePlain(a, b, across, along, l)
			return
		}
		pixels.LoadColumns(a, b, along, v[:])
		switch hasChanges := changeLines(&v, l); {
		case hasChanges && l.isOuter:
			pixels.StoreColumns(a, b, along, v[:])
		case hasChanges:
			pixels.StoreMiddleColumns(a, b, along, v[:])
		}
		return
	}
	first, second := pixels.NewView(a, across, 8, 8), pixels.NewView(b, across, 8, 8)
	for i := range v {
		v[i] = first.Load8(i * across).AsUint64x2().InterleaveLo(second.Load8(i * across).AsUint64x2()).AsUint8x16()
	}
	if !changeLines(&v, l) {
		return
	}
	for i := 1; i < 7; i++ {
		first.Store8(i*across, v[i])
		second.Store8(i*across, v[i].AsUint64x2().InterleaveHi(v[i].AsUint64x2()).AsUint8x16())
	}
}

// changeLines filters 16 lines across an edge. It returns false if there are no changes.
//
// Parameters:
//   - v: the pixels. Each vector has one pixel of each line. The edge is in the middle.
//   - l: the limits.
func changeLines(v *[8]archsimd.Uint8x16, l *limits) bool {
	p3, p2, p1, p0, q0, q1, q2, q3 := v[0], v[1], v[2], v[3], v[4], v[5], v[6], v[7]
	broadcast := func(value int32) archsimd.Uint8x16 { return archsimd.BroadcastUint8x16(uint8(value)) }
	jump := pixels.Differences(p0, q0)
	if !l.isOld {
		half := pixels.Differences(p1, q1).AsUint16x8().ShiftAllRight(1).AsUint8x16().And(broadcast(0x7F))
		jump = jump.AddSaturated(jump).AddSaturated(half)
	}
	mask := pixels.IsAtMost(jump, broadcast(l.edge))
	all := broadcast(0xFF)
	isHigh := all
	if !l.isSimple {
		near := pixels.Differences(p1, p0).Max(pixels.Differences(q1, q0))
		most := near.Max(pixels.Differences(p3, p2)).Max(pixels.Differences(p2, p1)).
			Max(pixels.Differences(q2, q1)).Max(pixels.Differences(q3, q2))
		mask = mask.And(pixels.IsAtMost(most, broadcast(l.inside)))
		isHigh = all.AndNot(pixels.IsAtMost(near, broadcast(l.high)))
	}
	if pixels.IsEmpty(mask) {
		return false
	}

	// A pixel without its half range is a number with a sign. Then all results have the correct limits.
	middle := broadcast(128)
	signed := func(x archsimd.Uint8x16) archsimd.Int8x16 { return x.Xor(middle).BitsToInt8() }
	b1, b0, a0, a1 := signed(p1), signed(p0), signed(q0), signed(q1) // Before and after the edge.
	step := a0.SubSaturated(b0)
	base := b1.SubSaturated(a1)
	if !l.isOuter {
		base = base.ToBits().And(isHigh).BitsToInt8()
	}
	change := base.AddSaturated(step).AddSaturated(step).AddSaturated(step).ToBits().And(mask)

	if l.isOuter {
		if smooth := change.AndNot(isHigh); !pixels.IsEmpty(smooth) {
			wide := smooth.BitsToInt8().ExtendToInt16()
			round, nine := archsimd.BroadcastInt16x16(63), wide.Mul(archsimd.BroadcastInt16x16(9))
			total := nine.Add(round)
			low := archsimd.BroadcastUint16x16(0xFF)
			for i := range 3 {
				part := pixels.ToBytes(total.ShiftAllRight(7).ToBits().And(low)).BitsToInt8()
				v[1+i] = signed(v[1+i]).AddSaturated(part).ToBits().Xor(middle)
				v[6-i] = signed(v[6-i]).SubSaturated(part).ToBits().Xor(middle)
				total = total.Add(nine)
			}
			archsimd.ClearAVXUpperBits()
			b0, a0 = signed(v[3]), signed(v[4])
		}
		change = change.And(isHigh)
	}

	// divide returns (x+add)/8 without a sign: 16 stands for zero.
	divide := func(add int8) archsimd.Uint8x16 {
		x := change.BitsToInt8().AddSaturated(archsimd.BroadcastInt8x16(add)).ToBits().Xor(middle)
		return x.AsUint16x8().ShiftAllRight(3).AsUint8x16().And(broadcast(31))
	}
	zero := broadcast(16)
	after := divide(4)
	var before archsimd.Uint8x16
	if l.isOld {
		isHalf := change.And(broadcast(7)).Equal(broadcast(4)).ToInt8x16().ToBits()
		before = after.Add(isHalf) // All bits of a lane are the number -1.
	} else {
		before = divide(3)
	}
	v[3] = b0.AddSaturated(before.Sub(zero).BitsToInt8()).ToBits().Xor(middle)
	v[4] = a0.SubSaturated(after.Sub(zero).BitsToInt8()).ToBits().Xor(middle)
	if !l.isOuter && !l.isSimple {
		outer := after.Average(zero).Sub(zero).AndNot(isHigh).And(mask).BitsToInt8() // This is (after+1)/2.
		v[2] = b1.AddSaturated(outer).ToBits().Xor(middle)
		v[5] = a1.SubSaturated(outer).ToBits().Xor(middle)
	}
	return true
}

// transform8AVX2 transforms the columns of four rows.
//
// Parameters:
//   - a, b, c, d: the rows. Each value is in the lower or the upper half of a vector.
func transform8AVX2(a, b, c, d archsimd.Int16x8) (r0, r1, r2, r3 archsimd.Int16x8) {
	// The factor 35468/65536 is too large for a number with a sign. Thus the code uses 35468/65536-1 and adds the number again.
	cosine := func(v archsimd.Int16x8) archsimd.Int16x8 { return v.MulHigh(archsimd.BroadcastInt16x8(20091)).Add(v) }
	sine := func(v archsimd.Int16x8) archsimd.Int16x8 {
		return v.MulHigh(archsimd.BroadcastInt16x8(35468 - 65536)).Add(v)
	}
	even, odd := a.Add(c), a.Sub(c)
	difference, sum := sine(b).Sub(cosine(d)), cosine(b).Add(sine(d))
	return even.Add(sum), odd.Add(difference), odd.Sub(difference), even.Sub(sum)
}

// turn exchanges the rows and the columns of a block with 4x4 values. Only the lower halves of the parameters are in use. The
// results have two rows each.
//
// Parameters:
//   - a, b, c, d: the rows.
func turn(a, b, c, d archsimd.Int16x8) (first, second archsimd.Int16x8) {
	x, y := a.InterleaveLo(b).ToBits().ReshapeToUint32s(), c.InterleaveLo(d).ToBits().ReshapeToUint32s()
	return x.InterleaveLo(y).ReshapeToUint16s().BitsToInt16(), x.InterleaveHi(y).ReshapeToUint16s().BitsToInt16()
}

// add8AVX2 is [add8] with vectors.
//
// Parameters: refer to [adder].
func add8AVX2(pix []uint8, stride int, block *[16]int16) {
	pixels.PrepareSmallVectors()
	upper := func(v archsimd.Int16x8) archsimd.Int16x8 {
		return v.ToBits().ReshapeToUint64s().InterleaveHi(v.ToBits().ReshapeToUint64s()).ReshapeToUint16s().BitsToInt16()
	}
	first, second := archsimd.LoadInt16x8(block[:8]), archsimd.LoadInt16x8(block[8:])
	archsimd.Int16x8{}.Store(block[:8])
	archsimd.Int16x8{}.Store(block[8:])
	x, y := turn(transform8AVX2(first, upper(first), second, upper(second)))
	round := archsimd.BroadcastInt16x8(4)
	r0, r1, r2, r3 := transform8AVX2(x.Add(round), upper(x), y, upper(y))
	x, y = turn(r0, r1, r2, r3)

	view := pixels.NewView(pix, stride, 4, 4)
	low := archsimd.LoadInt8x16Array(&pixels.LowBytes)
	for i, rows := range [2]archsimd.Int16x8{x, y} {
		at := 2 * i * stride
		old := view.Load4(at).AsUint32x4().InterleaveLo(view.Load4(at + stride).AsUint32x4()).AsUint8x16()
		sum := old.ExtendLo8ToUint16().BitsToInt16().Add(rows.ShiftAllRight(3))
		sum = sum.Max(archsimd.BroadcastInt16x8(0)).Min(archsimd.BroadcastInt16x8(255))
		new := sum.ToBits().AsUint8x16().PermuteOrZero(low)
		view.Store4(at, new)
		view.Store4(at+stride, new.AsUint32x4().PermuteScalars(1, 1, 1, 1).AsUint8x16())
	}
}
