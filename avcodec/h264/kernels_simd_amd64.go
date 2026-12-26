// H.264: vector code for the prediction and the deblocking filter
// Copyright (c) 2003-2010 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libavcodec/h264qpel_template.c, h264chroma_template.c and h264dsp_template.c in FFmpeg 9.1.

//go:build goexperiment.simd

package h264

import (
	"encoding/binary"
	"simd/archsimd"
)

func init() {
	byteKernels.Add("avx2", kernels[uint8]{
		halfHorizontalAVX2, halfVerticalAVX2, halfBothAVX2, meanBlockAVX2, moveChromaAVX2, deblockLumaAVX2, deblockChromaAVX2,
	}, archsimd.X86.AVX2())
}

// vectorSize is the number of samples that the vector code reads at the same time.
const vectorSize = 16

// canRead tells if a block has complete vectors in all rows. The last rows of a picture sometimes do not have them.
//
// Parameters:
//   - b: the block.
//   - width: the number of samples from the start of a row to the end of the last vector.
//   - height: the number of rows.
func canRead(b block[uint8], width, height int) bool { return len(b.pix) >= (height-1)*b.stride+width }

// load reads samples and extends them to 16 bits.
//
// Parameters:
//   - src: the samples.
func load(src []uint8) archsimd.Int16x16 {
	return archsimd.LoadUint8x16(src).ExtendToUint16().BitsToInt16()
}

// The positions of the lower bytes of 16-bit values, for the two halves of a vector.
var (
	lowBytes  = [16]int8{0, 2, 4, 6, 8, 10, 12, 14, -1, -1, -1, -1, -1, -1, -1, -1}
	highBytes = [16]int8{-1, -1, -1, -1, -1, -1, -1, -1, 0, 2, 4, 6, 8, 10, 12, 14}
)

// limitToBytes limits values to 8 bits.
//
// Parameters:
//   - v: the values.
func limitToBytes(v archsimd.Int16x16) archsimd.Uint8x16 {
	v = v.Max(archsimd.Int16x16{}).Min(archsimd.BroadcastInt16x16(255))
	low := v.GetLo().AsUint8x16().PermuteOrZero(archsimd.LoadInt8x16Array(&lowBytes))
	return low.Or(v.GetHi().AsUint8x16().PermuteOrZero(archsimd.LoadInt8x16Array(&highBytes)))
}

// store writes the first samples of a vector.
//
// Parameters:
//   - dst: the output.
//   - v: the samples.
//   - width: the number of samples, 16, 8, 4 or 2.
func store(dst []uint8, v archsimd.Uint8x16, width int) {
	switch width {
	case 16:
		v.Store(dst)
	case 8:
		binary.LittleEndian.PutUint64(dst, v.AsUint64x2().GetElem(0))
	case 4:
		binary.LittleEndian.PutUint32(dst, v.AsUint32x4().GetElem(0))
	default:
		binary.LittleEndian.PutUint16(dst, v.AsUint16x8().GetElem(0))
	}
}

// tap6Words is [tap6] for vectors.
//
// Parameters: refer to [tap6].
func tap6Words(a, b, c, d, e, f archsimd.Int16x16) archsimd.Int16x16 {
	// 20*(c+d) - 5*(b+e) is the same as 5*(4*(c+d) - (b+e)).
	v := c.Add(d).ShiftAllLeft(2).Sub(b.Add(e))
	return v.ShiftAllLeft(2).Add(v).Add(a).Add(f)
}

// alongRow applies the filter to the samples of one row.
//
// Parameters:
//   - src: the row.
func alongRow(src []uint8) archsimd.Int16x16 {
	src = src[:vectorSize+5]
	return tap6Words(load(src), load(src[1:]), load(src[2:]), load(src[3:]), load(src[4:]), load(src[5:]))
}

// halfHorizontalAVX2 is [halfHorizontal] with vectors.
//
// Parameters: refer to halfHorizontal.
func halfHorizontalAVX2(dst, src block[uint8], width, height int, most int32) {
	if !canRead(src, vectorSize+5, height) {
		halfHorizontal(dst, src, width, height, most)
		return
	}
	half := archsimd.BroadcastInt16x16(16)
	for y := range height {
		v := alongRow(src.pix[y*src.stride:])
		store(dst.pix[y*dst.stride:], limitToBytes(v.Add(half).ShiftAllRight(5)), width)
	}
	archsimd.ClearAVXUpperBits()
}

// halfVerticalAVX2 is [halfVertical] with vectors.
//
// Parameters: refer to halfVertical.
func halfVerticalAVX2(dst, src block[uint8], width, height int, most int32) {
	if !canRead(src, vectorSize, height+5) {
		halfVertical(dst, src, width, height, most)
		return
	}
	half := archsimd.BroadcastInt16x16(16)
	a, b, c := load(src.pix), load(src.pix[src.stride:]), load(src.pix[2*src.stride:])
	d, e := load(src.pix[3*src.stride:]), load(src.pix[4*src.stride:])
	for y := range height {
		f := load(src.pix[(y+5)*src.stride:])
		v := tap6Words(a, b, c, d, e, f)
		store(dst.pix[y*dst.stride:], limitToBytes(v.Add(half).ShiftAllRight(5)), width)
		a, b, c, d, e = b, c, d, e, f
	}
	archsimd.ClearAVXUpperBits()
}

// halfBothAVX2 is [halfBoth] with vectors.
//
// Parameters: refer to halfBoth.
func halfBothAVX2(dst, src block[uint8], width, height int, most int32) {
	if !canRead(src, vectorSize+5, height+5) {
		halfBoth(dst, src, width, height, most)
		return
	}
	// The sum of the products needs more than 16 bits. This order of additions and shifts gives the same result with 16 bits.
	// If one of the additions gets to the limit, the sample gets the largest or the smallest value in all cases.
	half := archsimd.BroadcastInt16x16(32)
	row := func(y int) archsimd.Int16x16 { return alongRow(src.pix[y*src.stride:]) }
	a, b, c, d, e := row(0), row(1), row(2), row(3), row(4)
	for y := range height {
		f := row(y + 5)
		outer, near, middle := a.Add(f), b.Add(e), c.Add(d)
		v := outer.Sub(near).ShiftAllRight(2).SubSaturated(near).AddSaturated(middle).ShiftAllRight(2).Add(middle)
		store(dst.pix[y*dst.stride:], limitToBytes(v.Add(half).ShiftAllRight(6)), width)
		a, b, c, d, e = b, c, d, e, f
	}
	archsimd.ClearAVXUpperBits()
}

// meanBlockAVX2 is [meanBlock] with vectors.
//
// Parameters: refer to meanBlock.
func meanBlockAVX2(dst, src block[uint8], width, height int) {
	if !canRead(src, vectorSize, height) || !canRead(dst, vectorSize, height) {
		meanBlock(dst, src, width, height)
		return
	}
	for y := range height {
		out := dst.pix[y*dst.stride:]
		store(out, archsimd.LoadUint8x16(out).Average(archsimd.LoadUint8x16(src.pix[y*src.stride:])), width)
	}
}

// moveChromaAVX2 is [moveChroma] with vectors.
//
// Parameters: refer to moveChroma.
func moveChromaAVX2(dst, src block[uint8], width, height, x, y int) {
	if x|y == 0 || width > 8 || !canRead(src, vectorSize+1, height+1) {
		moveChroma(dst, src, width, height, x, y)
		return
	}
	scale := func(v int) archsimd.Uint16x8 { return archsimd.BroadcastUint16x8(uint16(v)) }
	a, b, c, d := scale((8-x)*(8-y)), scale(x*(8-y)), scale((8-x)*y), scale(x*y)
	half, order := scale(32), archsimd.LoadInt8x16Array(&lowBytes)
	row := func(y int) (left, right archsimd.Uint16x8) {
		in := src.pix[y*src.stride:]
		return archsimd.LoadUint8x16(in).ExtendLo8ToUint16(), archsimd.LoadUint8x16(in[1:]).ExtendLo8ToUint16()
	}
	left, right := row(0)
	for i := range height {
		v := left.Mul(a).Add(right.Mul(b))
		left, right = row(i + 1)
		v = v.Add(left.Mul(c)).Add(right.Mul(d)).Add(half).ShiftAllRight(6)
		store(dst.pix[i*dst.stride:], v.AsUint8x16().PermuteOrZero(order), width)
	}
}

// The bytes of four 32-bit strengths that become the 16-bit strengths of 16 samples, for the two halves of a vector.
var (
	firstStrengths = [16]int8{0, 1, 0, 1, 0, 1, 0, 1, 4, 5, 4, 5, 4, 5, 4, 5}
	lastStrengths  = [16]int8{8, 9, 8, 9, 8, 9, 8, 9, 12, 13, 12, 13, 12, 13, 12, 13}
)

// spreadStrengths returns the strength for each of the 16 samples.
//
// Parameters:
//   - l: the thresholds.
func spreadStrengths(l *limits) archsimd.Int16x16 {
	v := archsimd.LoadInt32x4Array(&l.strengths).AsUint8x16()
	first := v.PermuteOrZero(archsimd.LoadInt8x16Array(&firstStrengths)).AsInt16x8()
	return archsimd.Int16x16{}.SetLo(first).SetHi(v.PermuteOrZero(archsimd.LoadInt8x16Array(&lastStrengths)).AsInt16x8())
}

// deblockLumaAVX2 is [deblockLuma] with vectors.
//
// Parameters: refer to deblockLuma.
func deblockLumaAVX2(pix []uint8, e edge, l *limits, most int32) {
	if e.run != 4 || e.at+2*e.across+15*e.along+vectorSize > len(pix) || e.across == 1 && e.at < 4 {
		deblockLuma(pix, e, l, most)
		return
	}
	at, step := e.at, e.across
	if e.along == 1 {
		p1, p0, q0, q1 := filterLumaWords(l,
			load(pix[at-3*step:]), load(pix[at-2*step:]), load(pix[at-step:]),
			load(pix[at:]), load(pix[at+step:]), load(pix[at+2*step:]))
		limitToBytes(p1).Store(pix[at-2*step:])
		limitToBytes(p0).Store(pix[at-step:])
		limitToBytes(q0).Store(pix[at:])
		limitToBytes(q1).Store(pix[at+step:])
	} else {
		p2, p1, p0, q0, q1, q2 := loadColumns(pix[at-4:], e.along)
		p1, p0, q0, q1 = filterLumaWords(l, p2, p1, p0, q0, q1, q2)
		storeColumns(pix[at-2:], e.along, p1, p0, q0, q1)
	}
	archsimd.ClearAVXUpperBits()
}

// between16 limits values to a symmetrical range.
//
// Parameters:
//   - v: the values.
//   - most: the largest absolute values.
func between16(v, most archsimd.Int16x16) archsimd.Int16x16 { return v.Max(most.Neg()).Min(most) }

// isNear compares the difference of two values with a threshold.
//
// Parameters:
//   - a, b: the values.
//   - most: the threshold.
func isNear(a, b, most archsimd.Int16x16) archsimd.Mask16x16 { return a.Sub(b).Abs().Less(most) }

// filterLumaWords returns the new values of the two samples before the edge and the two samples after it, for 16 positions
// on the edge.
//
// Parameters:
//   - l: the thresholds.
//   - p2, p1, p0: the samples before the edge.
//   - q0, q1, q2: the samples after the edge.
func filterLumaWords(l *limits, p2, p1, p0, q0, q1, q2 archsimd.Int16x16) (newP1, newP0, newQ0, newQ1 archsimd.Int16x16) {
	beta, strength := archsimd.BroadcastInt16x16(int16(l.beta)), spreadStrengths(l)
	one := archsimd.BroadcastInt16x16(1)
	used := isNear(p0, q0, archsimd.BroadcastInt16x16(int16(l.alpha))).And(isNear(p1, p0, beta)).And(isNear(q1, q0, beta))
	// A sample that must not change gets a strength of zero.
	used = used.And(strength.GreaterEqual(archsimd.Int16x16{}))
	strength = strength.Masked(used)
	usedP, usedQ := isNear(p2, p0, beta).And(used), isNear(q2, q0, beta).And(used)
	middle := p0.Add(q0).Add(one).ShiftAllRight(1)
	newP1 = p1.Add(between16(p2.Add(middle).ShiftAllRight(1).Sub(p1), strength.Masked(usedP)))
	newQ1 = q1.Add(between16(q2.Add(middle).ShiftAllRight(1).Sub(q1), strength.Masked(usedQ)))
	strength = strength.Add(one.Masked(usedP)).Add(one.Masked(usedQ))
	delta := q0.Sub(p0).ShiftAllLeft(2).Add(p1).Sub(q1).Add(archsimd.BroadcastInt16x16(4)).ShiftAllRight(3)
	delta = between16(delta, strength)
	return newP1, p0.Add(delta), q0.Sub(delta), newQ1
}

// loadColumns reads the three samples at the two sides of a vertical edge.
//
// Parameters:
//   - pix: the plane, from the fourth sample before the edge.
//   - stride: the distance between two rows.
func loadColumns(pix []uint8, stride int) (p2, p1, p0, q0, q1, q2 archsimd.Int16x16) {
	row := func(y int) archsimd.Int16x16 {
		above := archsimd.LoadUint8x16(pix[y*stride:]).ExtendLo8ToUint16().BitsToInt16()
		below := archsimd.LoadUint8x16(pix[(y+8)*stride:]).ExtendLo8ToUint16().BitsToInt16()
		return archsimd.Int16x16{}.SetLo(above).SetHi(below)
	}
	// Each step puts the elements of two rows at alternate positions.
	r0, r1, r2, r3, r4, r5, r6, r7 := row(0), row(1), row(2), row(3), row(4), row(5), row(6), row(7)
	a0, a1 := r0.InterleaveLoGrouped(r4), r0.InterleaveHiGrouped(r4)
	b0, b1 := r1.InterleaveLoGrouped(r5), r1.InterleaveHiGrouped(r5)
	c0, c1 := r2.InterleaveLoGrouped(r6), r2.InterleaveHiGrouped(r6)
	d0, d1 := r3.InterleaveLoGrouped(r7), r3.InterleaveHiGrouped(r7)
	e0, e1 := a0.InterleaveLoGrouped(c0), a0.InterleaveHiGrouped(c0)
	f0, f1 := b0.InterleaveLoGrouped(d0), b0.InterleaveHiGrouped(d0)
	g0, g1 := a1.InterleaveLoGrouped(c1), a1.InterleaveHiGrouped(c1)
	h0, h1 := b1.InterleaveLoGrouped(d1), b1.InterleaveHiGrouped(d1)
	return e0.InterleaveHiGrouped(f0), e1.InterleaveLoGrouped(f1), e1.InterleaveHiGrouped(f1),
		g0.InterleaveLoGrouped(h0), g0.InterleaveHiGrouped(h0), g1.InterleaveLoGrouped(h1)
}

// storeColumns writes the four samples next to a vertical edge.
//
// Parameters:
//   - pix: the plane, from the second sample before the edge.
//   - stride: the distance between two rows.
//   - p1, p0, q0, q1: the values.
func storeColumns(pix []uint8, stride int, p1, p0, q0, q1 archsimd.Int16x16) {
	limit := func(v archsimd.Int16x16) archsimd.Int16x16 {
		return v.Max(archsimd.Int16x16{}).Min(archsimd.BroadcastInt16x16(255))
	}
	// Each 16-bit element gets the values of two columns.
	left := limit(p1).Or(limit(p0).ShiftAllLeft(8))
	right := limit(q0).Or(limit(q1).ShiftAllLeft(8))
	var rows [16]uint32
	low, high := left.InterleaveLoGrouped(right).AsUint32x8(), left.InterleaveHiGrouped(right).AsUint32x8()
	low.GetLo().Store(rows[:])
	high.GetLo().Store(rows[4:])
	low.GetHi().Store(rows[8:])
	high.GetHi().Store(rows[12:])
	for y, v := range rows[:] { // Without the brackets, the program makes a copy with slow instructions.
		binary.LittleEndian.PutUint32(pix[y*stride:], v)
	}
}

// deblockChromaAVX2 is [deblockChroma] with vectors, for edges with eight samples.
//
// Parameters: refer to deblockLuma.
func deblockChromaAVX2(pix []uint8, e edge, l *limits, most int32) {
	if e.run != 2 || e.at+e.across+7*e.along+vectorSize > len(pix) {
		deblockChroma(pix, e, l, most)
		return
	}
	at, step := e.at, e.across
	row := func(at int) archsimd.Int16x8 {
		return archsimd.LoadUint8x16(pix[at:]).ExtendLo8ToUint16().BitsToInt16()
	}
	if e.along == 1 {
		p0, q0 := filterChromaWords(l, row(at-2*step), row(at-step), row(at), row(at+step))
		order := archsimd.LoadInt8x16Array(&lowBytes)
		store(pix[at-step:], p0.AsUint8x16().PermuteOrZero(order), 8)
		store(pix[at:], q0.AsUint8x16().PermuteOrZero(order), 8)
		return
	}
	// Each step puts the elements of two rows at alternate positions.
	at -= 2
	line := func(y int) archsimd.Int16x8 { return row(at + y*e.along) }
	r0, r1, r2, r3, r4, r5, r6, r7 := line(0), line(1), line(2), line(3), line(4), line(5), line(6), line(7)
	a0, a1, a2, a3 := r0.InterleaveLo(r4), r1.InterleaveLo(r5), r2.InterleaveLo(r6), r3.InterleaveLo(r7)
	b0, b1, b2, b3 := a0.InterleaveLo(a2), a1.InterleaveLo(a3), a0.InterleaveHi(a2), a1.InterleaveHi(a3)
	p0, q0 := filterChromaWords(l, b0.InterleaveLo(b1), b0.InterleaveHi(b1), b2.InterleaveLo(b3), b2.InterleaveHi(b3))
	var pairs [8]uint16
	p0.Or(q0.ShiftAllLeft(8)).AsUint16x8().StoreArray(&pairs)
	for y, v := range pairs[:] {
		binary.LittleEndian.PutUint16(pix[at+1+y*e.along:], v)
	}
}

// strengthPairs has the bytes of four 32-bit strengths that become the 16-bit strengths of eight samples.
var strengthPairs = [16]int8{0, 1, 0, 1, 4, 5, 4, 5, 8, 9, 8, 9, 12, 13, 12, 13}

// filterChromaWords returns the new values of the samples next to the edge, for eight positions on the edge.
//
// Parameters:
//   - l: the thresholds.
//   - p1, p0: the samples before the edge.
//   - q0, q1: the samples after the edge.
func filterChromaWords(l *limits, p1, p0, q0, q1 archsimd.Int16x8) (newP0, newQ0 archsimd.Int16x8) {
	beta, zero := archsimd.BroadcastInt16x8(int16(l.beta)), archsimd.Int16x8{}
	strength := archsimd.LoadInt32x4Array(&l.strengths).AsUint8x16().
		PermuteOrZero(archsimd.LoadInt8x16Array(&strengthPairs)).AsInt16x8()
	used := p0.Sub(q0).Abs().Less(archsimd.BroadcastInt16x8(int16(l.alpha))).
		And(p1.Sub(p0).Abs().Less(beta)).And(q1.Sub(q0).Abs().Less(beta)).And(strength.GreaterEqual(zero))
	strength = strength.Add(archsimd.BroadcastInt16x8(1)).Masked(used)
	delta := q0.Sub(p0).ShiftAllLeft(2).Add(p1).Sub(q1).Add(archsimd.BroadcastInt16x8(4)).ShiftAllRight(3)
	delta = delta.Max(strength.Neg()).Min(strength)
	largest := archsimd.BroadcastInt16x8(255)
	return p0.Add(delta).Max(zero).Min(largest), q0.Sub(delta).Max(zero).Min(largest)
}
