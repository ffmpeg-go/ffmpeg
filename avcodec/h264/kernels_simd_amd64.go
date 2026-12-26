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
	"simd/archsimd"

	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	byteKernels.Add("avx2", kernels[uint8]{
		halfHorizontalAVX2, halfVerticalAVX2, halfBothAVX2, copyBlock[uint8], meanBlockAVX2, moveChromaAVX2, deblockLumaAVX2, deblockChromaAVX2,
		addTransform4x4[uint8], addTransform8x8[uint8], addMean[uint8], weighBlockAVX2,
	}, archsimd.X86.AVX2())
	addAssembly() // This is last, because the assembly code is the fastest.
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
//   - at: the position of the first sample.
func load(src pixels.View, at int) archsimd.Int16x16 {
	return src.Load16(at).ExtendToUint16().BitsToInt16()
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
//   - src: the samples.
//   - at: the position of the first sample.
func alongRow(src pixels.View, at int) archsimd.Int16x16 {
	return tap6Words(load(src, at), load(src, at+1), load(src, at+2), load(src, at+3), load(src, at+4), load(src, at+5))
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
	in, out := pixels.NewView(src.pix, src.stride, vectorSize+5, height), pixels.NewView(dst.pix, dst.stride, width, height)
	from := 0
	for to := 0; to < height*dst.stride; to += dst.stride {
		out.StorePart(to, width, pixels.LimitToBytes(alongRow(in, from).Add(half).ShiftAllRight(5)))
		from += src.stride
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
	in, out := pixels.NewView(src.pix, src.stride, vectorSize, height+5), pixels.NewView(dst.pix, dst.stride, width, height)
	row := func(y int) archsimd.Int16x16 { return load(in, y*src.stride) }
	a, b, c, d, e := row(0), row(1), row(2), row(3), row(4)
	from := 5 * src.stride
	for to := 0; to < height*dst.stride; to += dst.stride {
		f := load(in, from)
		v := tap6Words(a, b, c, d, e, f)
		out.StorePart(to, width, pixels.LimitToBytes(v.Add(half).ShiftAllRight(5)))
		a, b, c, d, e = b, c, d, e, f
		from += src.stride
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
	in, out := pixels.NewView(src.pix, src.stride, vectorSize+5, height+5), pixels.NewView(dst.pix, dst.stride, width, height)
	row := func(y int) archsimd.Int16x16 { return alongRow(in, y*src.stride) }
	a, b, c, d, e := row(0), row(1), row(2), row(3), row(4)
	from := 5 * src.stride
	for to := 0; to < height*dst.stride; to += dst.stride {
		f := alongRow(in, from)
		outer, near, middle := a.Add(f), b.Add(e), c.Add(d)
		v := outer.Sub(near).ShiftAllRight(2).SubSaturated(near).AddSaturated(middle).ShiftAllRight(2).Add(middle)
		out.StorePart(to, width, pixels.LimitToBytes(v.Add(half).ShiftAllRight(6)))
		a, b, c, d, e = b, c, d, e, f
		from += src.stride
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
	pixels.PrepareSmallVectors()
	in, out := pixels.NewView(src.pix, src.stride, vectorSize, height), pixels.NewView(dst.pix, dst.stride, vectorSize, height)
	from := 0
	for to := 0; to < height*dst.stride; to += dst.stride {
		out.StorePart(to, width, out.Load16(to).Average(in.Load16(from)))
		from += src.stride
	}
}

// weighBlockAVX2 is [weighBlock] with vectors.
//
// Parameters: refer to weighBlock. The scales have 16 bits or less.
func weighBlockAVX2(dst, src block[uint8], width, height int, w weighting, _ int32) {
	pixels.PrepareSmallVectors()
	in, out := pixels.NewView(src.pix, src.stride, width, height), pixels.NewView(dst.pix, dst.stride, width, height)
	scales := archsimd.BroadcastInt32x4(w.scales[0]&0xFFFF | w.scales[1]<<16).AsInt16x8()
	offset, shift := archsimd.BroadcastInt32x4(w.offset), archsimd.BroadcastUint32x4(uint32(w.shift))
	// sum calculates the result for four samples, from pairs with one sample of each block.
	sum := func(pairs archsimd.Int16x8) archsimd.Int32x4 {
		return pairs.DotProductPairs(scales).Add(offset).ShiftRight(shift)
	}
	order := archsimd.LoadInt8x16Array(&pixels.LowBytes)
	zero, largest := archsimd.BroadcastInt16x8(0), archsimd.BroadcastInt16x8(255)
	columns := min(width, 8) // The function writes a block with 16 columns as two blocks.
	for y := range height {
		for x := 0; x < width; x += columns {
			to := y*dst.stride + x
			a := out.LoadPart(to, columns).ExtendLo8ToUint16().BitsToInt16()
			b := in.LoadPart(y*src.stride+x, columns).ExtendLo8ToUint16().BitsToInt16()
			v := sum(a.InterleaveLo(b)).SaturateToInt16Concat(sum(a.InterleaveHi(b)))
			out.StorePart(to, columns, v.Max(zero).Min(largest).ToBits().AsUint8x16().PermuteOrZero(order))
		}
	}
}

// moveChromaAVX2 is [moveChroma] with vectors.
//
// Parameters: refer to moveChroma.
func moveChromaAVX2(dst, src block[uint8], width, height, x, y int) {
	if x|y == 0 || width > 8 || !canRead(src, 9, height+1) {
		moveChroma(dst, src, width, height, x, y)
		return
	}
	pixels.PrepareSmallVectors()
	scale := func(v int) archsimd.Uint16x8 { return archsimd.BroadcastUint16x8(uint16(v)) }
	a, b, c, d := scale((8-x)*(8-y)), scale(x*(8-y)), scale((8-x)*y), scale(x*y)
	half, order := scale(32), archsimd.LoadInt8x16Array(&pixels.LowBytes)
	in, out := pixels.NewView(src.pix, src.stride, 9, height+1), pixels.NewView(dst.pix, dst.stride, width, height)
	row := func(at int) (left, right archsimd.Uint16x8) {
		return in.Load8(at).ExtendLo8ToUint16(), in.Load8(at + 1).ExtendLo8ToUint16()
	}
	left, right := row(0)
	from := src.stride
	for to := 0; to < height*dst.stride; to += dst.stride {
		v := left.Mul(a).Add(right.Mul(b))
		left, right = row(from)
		v = v.Add(left.Mul(c)).Add(right.Mul(d)).Add(half).ShiftAllRight(6)
		out.StorePart(to, width, v.AsUint8x16().PermuteOrZero(order))
		from += src.stride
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
	return archsimd.BroadcastInt16x16(0).SetLo(first).SetHi(v.PermuteOrZero(archsimd.LoadInt8x16Array(&lastStrengths)).AsInt16x8())
}

// deblockLumaAVX2 is [deblockLuma] with vectors.
//
// Parameters: refer to deblockLuma.
func deblockLumaAVX2(pix []uint8, e edge, l *limits, most int32) {
	if e.run != 4 || e.at+2*e.across+15*e.along+vectorSize > len(pix) || e.across == 1 && e.at < 4 {
		deblockLuma(pix, e, l, most)
		return
	}
	if step := e.across; e.along == 1 {
		rows := pixels.NewView(pix[e.at-3*step:], step, vectorSize, 6)
		p1, p0, q0, q1 := filterLumaWords(l,
			load(rows, 0), load(rows, step), load(rows, 2*step), load(rows, 3*step), load(rows, 4*step), load(rows, 5*step))
		rows.Store16(step, pixels.LimitToBytes(p1))
		rows.Store16(2*step, pixels.LimitToBytes(p0))
		rows.Store16(3*step, pixels.LimitToBytes(q0))
		rows.Store16(4*step, pixels.LimitToBytes(q1))
	} else {
		rows := pixels.NewView(pix[e.at-4:], e.along, 8, vectorSize)
		p2, p1, p0, q0, q1, q2 := loadColumns(rows, e.along)
		p1, p0, q0, q1 = filterLumaWords(l, p2, p1, p0, q0, q1, q2)
		storeColumns(rows, e.along, p1, p0, q0, q1)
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
	used = used.And(strength.GreaterEqual(archsimd.BroadcastInt16x16(0)))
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
//   - pix: the samples, from the fourth sample before the edge.
//   - stride: the distance between two rows.
func loadColumns(pix pixels.View, stride int) (p2, p1, p0, q0, q1, q2 archsimd.Int16x16) {
	row := func(y int) archsimd.Int16x16 {
		return pix.LoadPair8(y*stride, (y+8)*stride).ExtendToUint16().BitsToInt16()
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
//   - pix: the samples, from the fourth sample before the edge.
//   - stride: the distance between two rows.
//   - p1, p0, q0, q1: the values.
func storeColumns(pix pixels.View, stride int, p1, p0, q0, q1 archsimd.Int16x16) {
	limit := func(v archsimd.Int16x16) archsimd.Int16x16 {
		return v.Max(archsimd.BroadcastInt16x16(0)).Min(archsimd.BroadcastInt16x16(255))
	}
	// Each 16-bit element gets the values of two columns.
	left := limit(p1).Or(limit(p0).ShiftAllLeft(8))
	right := limit(q0).Or(limit(q1).ShiftAllLeft(8))
	low, high := left.InterleaveLoGrouped(right).AsUint32x8(), left.InterleaveHiGrouped(right).AsUint32x8()
	store := func(y int, rows archsimd.Uint32x4) { // It writes four rows.
		pix.Put4(y*stride+2, rows.GetElem(0))
		pix.Put4((y+1)*stride+2, rows.GetElem(1))
		pix.Put4((y+2)*stride+2, rows.GetElem(2))
		pix.Put4((y+3)*stride+2, rows.GetElem(3))
	}
	store(0, low.GetLo())
	store(4, high.GetLo())
	store(8, low.GetHi())
	store(12, high.GetHi())
}

// deblockChromaAVX2 is [deblockChroma] with vectors, for edges with eight samples.
//
// Parameters: refer to deblockLuma.
func deblockChromaAVX2(pix []uint8, e edge, l *limits, most int32) {
	if e.run != 2 || e.at+e.across+7*e.along+vectorSize > len(pix) {
		deblockChroma(pix, e, l, most)
		return
	}
	pixels.PrepareSmallVectors()
	step, number := e.across, 4 // The stride and the number of rows.
	if e.along != 1 {
		step, number = e.along, 8
	}
	rows := pixels.NewView(pix[e.at-2*e.across:], step, 8, number)
	row := func(at int) archsimd.Int16x8 { return rows.Load8(at).ExtendLo8ToUint16().BitsToInt16() }
	if e.along == 1 {
		p0, q0 := filterChromaWords(l, row(0), row(step), row(2*step), row(3*step))
		order := archsimd.LoadInt8x16Array(&pixels.LowBytes)
		rows.Store8(step, p0.AsUint8x16().PermuteOrZero(order))
		rows.Store8(2*step, q0.AsUint8x16().PermuteOrZero(order))
		return
	}
	// Each step puts the elements of two rows at alternate positions.
	line := func(y int) archsimd.Int16x8 { return row(y * step) }
	r0, r1, r2, r3, r4, r5, r6, r7 := line(0), line(1), line(2), line(3), line(4), line(5), line(6), line(7)
	a0, a1, a2, a3 := r0.InterleaveLo(r4), r1.InterleaveLo(r5), r2.InterleaveLo(r6), r3.InterleaveLo(r7)
	b0, b1, b2, b3 := a0.InterleaveLo(a2), a1.InterleaveLo(a3), a0.InterleaveHi(a2), a1.InterleaveHi(a3)
	p0, q0 := filterChromaWords(l, b0.InterleaveLo(b1), b0.InterleaveHi(b1), b2.InterleaveLo(b3), b2.InterleaveHi(b3))
	pairs := p0.Or(q0.ShiftAllLeft(8)).AsUint16x8()
	low, high := pairs.AsUint64x2().GetElem(0), pairs.AsUint64x2().GetElem(1)
	for y := range 4 {
		rows.Put2(y*step+1, uint16(low>>(16*y)))
		rows.Put2((y+4)*step+1, uint16(high>>(16*y)))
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
	beta, zero := archsimd.BroadcastInt16x8(int16(l.beta)), archsimd.BroadcastInt16x8(0)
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
