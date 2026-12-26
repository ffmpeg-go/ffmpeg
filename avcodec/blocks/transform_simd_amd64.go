// Vector code for the transforms
// Copyright (C) 1991-1996, Thomas G. Lane
// Copyright (c) 2001 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libavcodec/jfdctint_template.c, libavcodec/simple_idct_template.c, libavcodec/pixblockdsp.c and
// libavcodec/idctdsp.c in FFmpeg 9.1.

//go:build goexperiment.simd

package blocks

import (
	"simd/archsimd"

	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	hasAVX2 := archsimd.X86.AVX2()
	Forward.Add("avx2", forwardDCTAVX2, hasAVX2)
	Inverse.Add("avx2", inverseDCTAVX2, hasAVX2)
	Read.Add("avx2", readPixelsAVX2, hasAVX2)
	Subtract.Add("avx2", subtractPixelsAVX2, hasAVX2)
	Add.Add("avx2", addPixelsAVX2, hasAVX2)
	Write.Add("avx2", writePixelsAVX2, hasAVX2)
	AddValue.Add("avx2", addValueAVX2, hasAVX2)
	InverseOn2.Add("avx2", inverseOn2AVX2, hasAVX2)
	FilterLeftOn2.Add("avx2", filterLeftOn2AVX2, hasAVX2)
	FilterAboveOn2.Add("avx2", filterAboveOn2AVX2, hasAVX2)
	AddMean.Add("avx2", addMeanAVX2, hasAVX2)
}

// wideRows has the rows of a block. The values have 32 bits, because the transforms need them for the products.
type wideRows [8]archsimd.Int32x8

// load reads the rows of a block.
//
// Parameters:
//   - b: the block.
func (r *wideRows) load(b *Block) {
	for y := 0; y < 8; y += 2 {
		pair := archsimd.LoadInt16x16(b[y*8:])
		r[y], r[y+1] = pair.GetLo().ExtendToInt32(), pair.GetHi().ExtendToInt32()
	}
}

// store writes the rows to a block.
//
// Parameters:
//   - b: gets the rows.
func (r *wideRows) store(b *Block) {
	for y := 0; y < 8; y += 2 {
		left, right := r[y].ConcatPermute128Scalars(0, 2, r[y+1]), r[y].ConcatPermute128Scalars(1, 3, r[y+1])
		left.SaturateToInt16ConcatGrouped(right).Store(b[y*8:])
	}
}

// transpose exchanges the rows and the columns. It has no local arrays, because the compiler clears an array with instructions
// that are slow between vector operations.
func (r *wideRows) transpose() {
	for i := range 2 {
		four := r[4*i : 4*i+4 : 4*i+4]
		a, b := four[0].InterleaveLoGrouped(four[1]).AsInt64x4(), four[0].InterleaveHiGrouped(four[1]).AsInt64x4()
		c, d := four[2].InterleaveLoGrouped(four[3]).AsInt64x4(), four[2].InterleaveHiGrouped(four[3]).AsInt64x4()
		four[0], four[1] = a.InterleaveLoGrouped(c).AsInt32x8(), a.InterleaveHiGrouped(c).AsInt32x8()
		four[2], four[3] = b.InterleaveLoGrouped(d).AsInt32x8(), b.InterleaveHiGrouped(d).AsInt32x8()
	}
	for i := range 4 {
		r[i], r[i+4] = r[i].ConcatPermute128Scalars(0, 2, r[i+4]), r[i].ConcatPermute128Scalars(1, 3, r[i+4])
	}
}

// keepWords removes all but the lower 16 bits of the values. The plain code writes them to words after each step.
//
// Parameters:
//   - v: the values.
func keepWords(v archsimd.Int32x8) archsimd.Int32x8 { return v.ShiftAllLeft(16).ShiftAllRight(16) }

// The number of bits in a shift must be constant. The compiler moves a variable to a vector with a slow instruction.

// endForward removes the additional bits of the products in the forward transform.
//
// Parameters:
//   - v: the values.
//   - isLast: refer to [wideRows.forward].
func endForward(v archsimd.Int32x8, isLast bool) archsimd.Int32x8 {
	if isLast {
		return keepWords(v.ShiftAllRight(13 + 4))
	}
	return keepWords(v.ShiftAllRight(13 - 4))
}

// endInverse removes the additional bits of the products in the inverse transform.
//
// Parameters:
//   - v: the values.
//   - isLast: refer to [wideRows.inverse].
func endInverse(v archsimd.Int32x8, isLast bool) archsimd.Int32x8 {
	if isLast {
		return keepWords(v.ShiftAllRight(20))
	}
	return keepWords(v.ShiftAllRight(11))
}

// times multiplies all values by a constant.
//
// Parameters:
//   - v: the values.
//   - factor: the constant.
func times(v archsimd.Int32x8, factor int32) archsimd.Int32x8 {
	return v.Mul(archsimd.BroadcastInt32x8(factor))
}

// forwardDCTAVX2 is [forwardDCT] with vectors.
//
// Parameters: refer to forwardDCT.
func forwardDCTAVX2(b *Block) {
	var r wideRows
	r.load(b)
	r.transpose()
	r.forward(false)
	r.transpose()
	r.forward(true)
	r.store(b)
	archsimd.ClearAVXUpperBits()
}

// forward does the same as [forwardLine] for all columns.
//
// Parameters:
//   - isLast: true for the second step, which removes the additional bits.
func (r *wideRows) forward(isLast bool) {
	s0, s1, s2, s3 := r[0].Add(r[7]), r[1].Add(r[6]), r[2].Add(r[5]), r[3].Add(r[4])
	d0, d1, d2, d3 := r[0].Sub(r[7]), r[1].Sub(r[6]), r[2].Sub(r[5]), r[3].Sub(r[4])

	// The even part.
	a, b, c, d := s0.Add(s3), s1.Add(s2), s1.Sub(s2), s0.Sub(s3)
	sum, difference, round := a.Add(b), a.Sub(b), archsimd.BroadcastInt32x8(1<<(13-4-1))
	if isLast {
		half := archsimd.BroadcastInt32x8(1 << 3)
		sum, difference = sum.Add(half).ShiftAllRight(4), difference.Add(half).ShiftAllRight(4)
		round = archsimd.BroadcastInt32x8(1 << (13 + 4 - 1))
	} else {
		sum, difference = sum.ShiftAllLeft(4), difference.ShiftAllLeft(4)
	}
	r[0], r[4] = keepWords(sum), keepWords(difference)
	z := times(c.Add(d), fix0541).Add(round)
	r[2] = endForward(z.Add(times(d, fix0765)), isLast)
	r[6] = endForward(z.Sub(times(c, fix1847)), isLast)

	// The odd part.
	z3, z4 := d3.Add(d1), d2.Add(d0)
	z5 := times(z3.Add(z4), fix1175).Add(round)
	z1, z2 := times(d3.Add(d0), -fix0899), times(d2.Add(d1), -fix2562)
	z3, z4 = z5.Sub(times(z3, fix1961)), z5.Sub(times(z4, fix0390))
	r[7] = endForward(times(d3, fix0298).Add(z1).Add(z3), isLast)
	r[5] = endForward(times(d2, fix2053).Add(z2).Add(z4), isLast)
	r[3] = endForward(times(d1, fix3072).Add(z2).Add(z3), isLast)
	r[1] = endForward(times(d0, fix1501).Add(z1).Add(z4), isLast)
}

// inverseDCTAVX2 is [inverseDCT] with vectors.
//
// Parameters: refer to inverseDCT.
func inverseDCTAVX2(b *Block) {
	var r wideRows
	r.load(b)
	r.transpose()
	mean := r[0]
	others := r[1].Or(r[2]).Or(r[3]).Or(r[4]).Or(r[5]).Or(r[6]).Or(r[7])
	r.inverse(false)
	// A row that has only the first coefficient has a different result.
	isSimple, value := others.Equal(archsimd.Int32x8{}), keepWords(mean.ShiftAllLeft(3))
	for i := range r {
		r[i] = value.IfElse(isSimple, r[i])
	}
	r.transpose()
	r.inverse(true)
	r.store(b)
	archsimd.ClearAVXUpperBits()
}

// inverse does the same as [inverseLine] for all columns.
//
// Parameters:
//   - isLast: true for the second step.
func (r *wideRows) inverse(isLast bool) {
	round := archsimd.BroadcastInt32x8(1 << 10)
	if isLast {
		round = archsimd.BroadcastInt32x8((1 << 19) / w4 * w4)
	}
	v1, v2, v3, v5, v6, v7 := r[1], r[2], r[3], r[5], r[6], r[7]
	even0, even4 := times(r[0], w4).Add(round), times(r[4], w4)
	outer, inner := times(v2, w2).Add(times(v6, w6)), times(v2, w6).Sub(times(v6, w2))
	sum, difference := even0.Add(even4), even0.Sub(even4)
	a0, a1, a2, a3 := sum.Add(outer), difference.Add(inner), difference.Sub(inner), sum.Sub(outer)
	b0 := times(v1, w1).Add(times(v3, w3)).Add(times(v5, w5)).Add(times(v7, w7))
	b1 := times(v1, w3).Sub(times(v3, w7)).Sub(times(v5, w1)).Sub(times(v7, w5))
	b2 := times(v1, w5).Sub(times(v3, w1)).Add(times(v5, w7)).Add(times(v7, w3))
	b3 := times(v1, w7).Sub(times(v3, w5)).Add(times(v5, w3)).Sub(times(v7, w1))
	r[0], r[7] = endInverse(a0.Add(b0), isLast), endInverse(a0.Sub(b0), isLast)
	r[1], r[6] = endInverse(a1.Add(b1), isLast), endInverse(a1.Sub(b1), isLast)
	r[2], r[5] = endInverse(a2.Add(b2), isLast), endInverse(a2.Sub(b2), isLast)
	r[3], r[4] = endInverse(a3.Add(b3), isLast), endInverse(a3.Sub(b3), isLast)
}

// narrowRows has the rows of a block as numbers with 16 bits.
type narrowRows [8]archsimd.Int16x8

// transpose exchanges the rows and the columns. Each step puts row n+4 between the numbers of row n.
func (r *narrowRows) transpose() {
	for range 3 {
		r[0], r[1], r[2], r[3], r[4], r[5], r[6], r[7] = r[0].InterleaveLo(r[4]), r[0].InterleaveHi(r[4]),
			r[1].InterleaveLo(r[5]), r[1].InterleaveHi(r[5]), r[2].InterleaveLo(r[6]), r[2].InterleaveHi(r[6]),
			r[3].InterleaveLo(r[7]), r[3].InterleaveHi(r[7])
	}
}

// inverseOn2AVX2 is [inverseOn2] with vectors. The results are equal if all sums have 16 bits, which is so in a correct stream.
//
// Parameters: refer to inverseOn2.
func inverseOn2AVX2(b *Block, offset int32) {
	pixels.PrepareSmallVectors()
	var r narrowRows
	for i := range r {
		r[i] = archsimd.LoadInt16x8(b[8*i:])
	}
	r.transpose()
	r.inverseOn2(0)
	r.transpose()
	r.inverseOn2(int16(8 + offset<<4))
	for i := range r {
		r[i].ShiftAllRight(4).Store(b[8*i:])
	}
}

// inverseOn2 does the same as [inverseLineOn2] for all columns.
//
// Parameters:
//   - round: refer to inverseLineOn2.
func (r *narrowRows) inverseOn2(round int16) {
	// less is the product with a cosine that is less than one half. more is for the others, which do not fit in 16 bits with a sign.
	less := func(v archsimd.Int16x8, cosine int16) archsimd.Int16x8 {
		return v.MulHigh(archsimd.BroadcastInt16x8(cosine))
	}
	more := func(v archsimd.Int16x8, cosine int32) archsimd.Int16x8 {
		return v.MulHigh(archsimd.BroadcastInt16x8(int16(cosine - 1<<16))).Add(v)
	}
	a, b := more(r[1], cosine1).Add(less(r[7], cosine7)), less(r[1], cosine7).Sub(more(r[7], cosine1))
	c, d := more(r[3], cosine3).Add(more(r[5], cosine5)), more(r[5], cosine3).Sub(more(r[3], cosine5))
	odd0, odd1, odd2, odd3 := a.Add(c), more(a.Sub(c), cosine4), more(b.Sub(d), cosine4), b.Add(d)
	add := archsimd.BroadcastInt16x8(round)
	e, f := more(r[0].Add(r[4]), cosine4).Add(add), more(r[0].Sub(r[4]), cosine4).Add(add)
	g, h := more(r[2], cosine2).Add(less(r[6], cosine6)), less(r[2], cosine6).Sub(more(r[6], cosine2))
	x0, x1, x2, x3 := e.Add(g), f.Add(odd1), f.Sub(odd1), e.Sub(g)
	y1, y2 := odd2.Add(h), odd2.Sub(h)
	r[0], r[7] = x0.Add(odd0), x0.Sub(odd0)
	r[1], r[2] = x1.Add(y1), x1.Sub(y1)
	r[3], r[4] = x3.Add(odd3), x3.Sub(odd3)
	r[5], r[6] = x2.Add(y2), x2.Sub(y2)
}

// filterOn2 does the same as [FilterEdge] for 8 positions along the edge. It returns the pixels before and after the edge, 8 of each.
//
// Parameters:
//   - a, b: the two pixels before the edge.
//   - c, d: the two pixels after the edge.
//   - limit: refer to FilterEdge.
func filterOn2(a, b, c, d archsimd.Uint8x16, limit int32) archsimd.Uint8x16 {
	word := func(v archsimd.Uint8x16) archsimd.Int16x8 { return v.ExtendLo8ToUint16().AsInt16x8() }
	before, after := word(b), word(c)
	step := after.Sub(before)
	v := word(a).Sub(word(d)).Add(step).Add(step).Add(step).Add(archsimd.BroadcastInt16x8(4)).ShiftAllRight(3)
	size := v.Abs()
	// The size decreases again above the limit, and is not less than zero.
	size = size.Min(archsimd.BroadcastInt16x8(int16(2 * limit)).Sub(size).Max(archsimd.Int16x8{})).MulSign(v)
	return pixels.LimitToBytes(archsimd.Int16x16{}.SetLo(before.Add(size)).SetHi(after.Sub(size)))
}

// filterAboveOn2AVX2 is the vector version of [FilterAboveOn2].
//
// Parameters: refer to FilterAboveOn2.
func filterAboveOn2AVX2(pix []byte, stride int, limit int32) {
	rows := pixels.NewView(pix, stride, 8, 4)
	rows.StorePair8(stride, 2*stride, filterOn2(rows.Load8(0), rows.Load8(stride), rows.Load8(2*stride), rows.Load8(3*stride), limit))
	archsimd.ClearAVXUpperBits()
}

// These are the sequences of bytes that exchange rows and columns.
var (
	fourColumns = [16]int8{0, 4, 8, 12, 1, 5, 9, 13, 2, 6, 10, 14, 3, 7, 11, 15}
	twoColumns  = [16]int8{0, 8, 1, 9, 2, 10, 3, 11, 4, 12, 5, 13, 6, 14, 7, 15}
)

// filterLeftOn2AVX2 is the vector version of [FilterLeftOn2].
//
// Parameters: refer to FilterLeftOn2.
func filterLeftOn2AVX2(pix []byte, stride int, limit int32) {
	pixels.PrepareSmallVectors()
	rows := pixels.NewView(pix, stride, 4, 8)
	// four returns the columns of four rows. Each group of 4 bytes is a column.
	four := func(at int) archsimd.Uint32x4 {
		first := rows.Load4(at).AsUint32x4().InterleaveLo(rows.Load4(at + stride).AsUint32x4()).AsUint64x2()
		second := rows.Load4(at + 2*stride).AsUint32x4().InterleaveLo(rows.Load4(at + 3*stride).AsUint32x4()).AsUint64x2()
		return first.InterleaveLo(second).AsUint8x16().PermuteOrZero(archsimd.LoadInt8x16Array(&fourColumns)).AsUint32x4()
	}
	upper, lower := four(0), four(4*stride)
	ab, cd := upper.InterleaveLo(lower).AsUint64x2(), upper.InterleaveHi(lower).AsUint64x2()
	out := filterOn2(ab.AsUint8x16(), ab.InterleaveHi(ab).AsUint8x16(), cd.AsUint8x16(), cd.InterleaveHi(cd).AsUint8x16(), limit)
	pairs := out.PermuteOrZero(archsimd.LoadInt8x16Array(&twoColumns)).AsUint16x8()
	rows.Put2(1, pairs.GetElem(0))
	rows.Put2(stride+1, pairs.GetElem(1))
	rows.Put2(2*stride+1, pairs.GetElem(2))
	rows.Put2(3*stride+1, pairs.GetElem(3))
	rows.Put2(4*stride+1, pairs.GetElem(4))
	rows.Put2(5*stride+1, pairs.GetElem(5))
	rows.Put2(6*stride+1, pairs.GetElem(6))
	rows.Put2(7*stride+1, pairs.GetElem(7))
	archsimd.ClearAVXUpperBits()
}

// readPixelsAVX2 is [readPixels] with vectors.
//
// Parameters: refer to readPixels.
func readPixelsAVX2(b *Block, src []byte, stride int) {
	in := pixels.NewView(src, stride, 8, 8)
	for y := 0; y < 8; y += 2 {
		in.LoadPair8(y*stride, (y+1)*stride).ExtendToUint16().AsInt16x16().StoreArray((*[16]int16)(b[y*8:]))
	}
	archsimd.ClearAVXUpperBits()
}

// subtractPixelsAVX2 is [subtractPixels] with vectors.
//
// Parameters: refer to subtractPixels.
func subtractPixelsAVX2(d *Block, a, b []byte, stride int) {
	p, q := pixels.NewView(a, stride, 8, 8), pixels.NewView(b, stride, 8, 8)
	for y := 0; y < 8; y += 2 {
		v := p.LoadPair8(y*stride, (y+1)*stride).ExtendToUint16().Sub(q.LoadPair8(y*stride, (y+1)*stride).ExtendToUint16())
		v.AsInt16x16().StoreArray((*[16]int16)(d[y*8:]))
	}
	archsimd.ClearAVXUpperBits()
}

// addPixelsAVX2 is [addPixels] with vectors.
//
// Parameters: refer to addPixels.
func addPixelsAVX2(dst []byte, stride int, b *Block) {
	out := pixels.NewView(dst, stride, 8, 8)
	for y := 0; y < 8; y += 2 {
		v := out.LoadPair8(y*stride, (y+1)*stride).ExtendToUint16().AsInt16x16().AddSaturated(archsimd.LoadInt16x16Array((*[16]int16)(b[y*8:])))
		out.StorePair8(y*stride, (y+1)*stride, pixels.LimitToBytes(v))
	}
	archsimd.ClearAVXUpperBits()
}

// writePixelsAVX2 is [writePixels] with vectors.
//
// Parameters: refer to writePixels.
func writePixelsAVX2(dst []byte, stride int, b *Block) {
	out := pixels.NewView(dst, stride, 8, 8)
	for y := 0; y < 8; y += 2 {
		out.StorePair8(y*stride, (y+1)*stride, pixels.LimitToBytes(archsimd.LoadInt16x16Array((*[16]int16)(b[y*8:]))))
	}
	archsimd.ClearAVXUpperBits()
}

// addMeanAVX2 is [addMean] with vectors.
//
// Parameters: refer to addMean.
func addMeanAVX2(dst []byte, stride int, mean int16) { addValueAVX2(dst, stride, inverseMean(mean)) }

// addValueAVX2 is [addValue] with vectors.
//
// Parameters: refer to addValue.
func addValueAVX2(dst []byte, stride int, v int32) {
	pixels.PrepareSmallVectors()
	out := pixels.NewView(dst, stride, 8, 8)
	more, less := archsimd.BroadcastUint8x16(clipByte(v)), archsimd.BroadcastUint8x16(clipByte(-v))
	for y := 0; y < 8; y += 2 {
		first, second := y*stride, (y+1)*stride
		out.StorePair8(first, second, out.LoadPair8(first, second).AddSaturated(more).SubSaturated(less))
	}
}
