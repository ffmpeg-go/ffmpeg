// VP9: vector code for the prediction and the loop filter
// Copyright (C) 2013 Ronald S. Bultje <rsbultje gmail com>
// Copyright (C) 2013 Clément Bœsch <u pkh me>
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

// Ported to Go from libavcodec/vp9dsp_template.c in FFmpeg 9.1.

//go:build goexperiment.simd

package vp9

import (
	"encoding/binary"
	"simd/archsimd"
)

func init() {
	byteKernels.Add("avx2", kernels[uint8]{
		filterBlockAVX2, copyBlockAVX2, addTransformAVX2, addWalsh[uint8, int32], addValueAVX2, filterEdgeAVX2, predictGradientAVX2,
	}, archsimd.X86.AVX2())
}

// vectorSize is the number of samples in the largest vector.
const vectorSize = 32

// canRead tells if an area has complete vectors in all rows. The last rows of a plane sometimes do not have them.
//
// Parameters:
//   - a: the area.
//   - width: the number of samples from the start of a row to the end of the last vector.
//   - height: the number of rows.
func canRead(a area[uint8], width, height int) bool { return len(a.pix) >= (height-1)*a.stride+width }

// loadPart reads the first samples of a vector. It does not read other samples, because a different goroutine can write them.
//
// Parameters:
//   - src: the samples.
//   - width: the number of samples, 32, 16, 8 or 4.
func loadPart(src []uint8, width int) (v archsimd.Uint8x32) {
	switch width {
	case 32:
		return archsimd.LoadUint8x32(src)
	case 16:
		return v.SetLo(archsimd.LoadUint8x16(src))
	case 8:
		return v.SetLo(archsimd.Uint64x2{}.SetElem(0, binary.LittleEndian.Uint64(src)).AsUint8x16())
	}
	return v.SetLo(archsimd.Uint32x4{}.SetElem(0, binary.LittleEndian.Uint32(src)).AsUint8x16())
}

// storePart writes the first samples of a vector.
//
// Parameters:
//   - dst: the output.
//   - v: the samples.
//   - width: refer to [loadPart].
func storePart(dst []uint8, v archsimd.Uint8x32, width int) {
	switch width {
	case 32:
		v.Store(dst)
	case 16:
		v.GetLo().Store(dst)
	case 8:
		binary.LittleEndian.PutUint64(dst, v.GetLo().AsUint64x2().GetElem(0))
	default:
		binary.LittleEndian.PutUint32(dst, v.GetLo().AsUint32x4().GetElem(0))
	}
}

// tapPairs has the factors of a filter for two adjacent samples in each vector.
type tapPairs [4]archsimd.Int8x32

// newTapPairs changes a filter to vectors. No factor can be 128.
//
// Parameters:
//   - f: the filter.
func newTapPairs(f *taps) (p tapPairs) {
	for i := range p {
		p[i] = archsimd.BroadcastInt16x16(f[2*i]&0xFF | f[2*i+1]<<8).AsInt8x32()
	}
	return p
}

// combine applies a filter to pairs of samples. The result has 16-bit values that are not less than zero.
//
// Parameters:
//   - f: the filter.
//   - a, b, c, d: the pairs.
func (f *tapPairs) combine(a, b, c, d archsimd.Uint8x32) archsimd.Uint16x16 {
	outer := a.DotProductPairsSaturated(f[0]).Add(d.DotProductPairsSaturated(f[3]))
	x, y := b.DotProductPairsSaturated(f[1]), c.DotProductPairsSaturated(f[2])
	// The sum of all products can be larger than 16 bits. With this order, only the last steps can exceed the limit.
	total := outer.AddSaturated(x.Min(y)).AddSaturated(x.Max(y)).AddSaturated(archsimd.BroadcastInt16x16(64))
	return total.ShiftAllRight(7).Max(archsimd.Int16x16{}).ToBits()
}

// filterBlockAVX2 is [filterBlock] with vectors.
//
// Parameters: refer to filterFunc.
func filterBlockAVX2(dst, src area[uint8], step, width, height int, f *taps, mix bool, most int32) {
	total := (width + vectorSize - 1) &^ (vectorSize - 1)
	if !canRead(src, 7*step+total, height) {
		filterBlock(dst, src, step, width, height, f, mix, most)
		return
	}
	pairs := newTapPairs(f)
	for x := 0; x < width; x += vectorSize {
		out, in := area[uint8]{dst.pix[x:], dst.stride}, area[uint8]{src.pix[x:], src.stride}
		if part := min(width, vectorSize); step == 1 {
			filterRowsAVX2(out, in, part, height, &pairs, mix)
		} else {
			filterColumnsAVX2(out, in, part, height, &pairs, mix)
		}
	}
	archsimd.ClearAVXUpperBits()
}

// finish joins the results for the even and the odd columns and writes them.
//
// Parameters:
//   - dst: the output.
//   - even, odd: the results.
//   - width, mix: refer to [filterFunc].
func finish(dst []uint8, even, odd archsimd.Uint16x16, width int, mix bool) {
	v := even.Or(odd.ShiftAllLeft(8)).AsUint8x32()
	if mix {
		v = v.Average(loadPart(dst, width))
	}
	storePart(dst, v, width)
}

// filterRowsAVX2 filters in the horizontal direction. A vector that starts at an even column has the pairs of samples for all
// even columns.
//
// Parameters:
//   - dst, src, width, height, mix: refer to [filterFunc]. The width is not more than 32.
//   - f: the filter.
func filterRowsAVX2(dst, src area[uint8], width, height int, f *tapPairs, mix bool) {
	for y := range height {
		in := src.pix[y*src.stride:][:vectorSize+7]
		at := func(i int) archsimd.Uint8x32 { return archsimd.LoadUint8x32(in[i:]) }
		finish(dst.pix[y*dst.stride:], f.combine(at(0), at(2), at(4), at(6)), f.combine(at(1), at(3), at(5), at(7)), width, mix)
	}
}

// pairRows joins the samples of two rows to pairs, for the even and the odd columns.
//
// Parameters:
//   - a, b: the rows.
func pairRows(a, b archsimd.Uint8x32) (even, odd archsimd.Uint8x32) {
	low := archsimd.BroadcastUint16x16(0xFF)
	x, y := a.AsUint16x16(), b.AsUint16x16()
	return x.And(low).Or(y.ShiftAllLeft(8)).AsUint8x32(), x.ShiftAllRight(8).Or(y.AndNot(low)).AsUint8x32()
}

// filterColumnsAVX2 filters in the vertical direction. Each pair of rows is for four rows of the output.
//
// Parameters:
//   - dst, src, width, height, mix: refer to [filterFunc]. The width is not more than 32.
//   - f: the filter.
func filterColumnsAVX2(dst, src area[uint8], width, height int, f *tapPairs, mix bool) {
	row := func(y int) archsimd.Uint8x32 { return archsimd.LoadUint8x32(src.pix[y*src.stride:]) }
	r0, r1, r2, r3, r4, r5, r6 := row(0), row(1), row(2), row(3), row(4), row(5), row(6)
	a0, b0 := pairRows(r0, r1)
	a1, b1 := pairRows(r1, r2)
	a2, b2 := pairRows(r2, r3)
	a3, b3 := pairRows(r3, r4)
	a4, b4 := pairRows(r4, r5)
	a5, b5 := pairRows(r5, r6)
	last := r6
	for y := range height {
		next := row(y + 7)
		a6, b6 := pairRows(last, next)
		finish(dst.pix[y*dst.stride:], f.combine(a0, a2, a4, a6), f.combine(b0, b2, b4, b6), width, mix)
		a0, a1, a2, a3, a4, a5 = a1, a2, a3, a4, a5, a6
		b0, b1, b2, b3, b4, b5 = b1, b2, b3, b4, b5, b6
		last = next
	}
}

// copyBlockAVX2 is [copyBlock] with vectors.
//
// Parameters: refer to copyBlock.
func copyBlockAVX2(dst, src area[uint8], width, height int, mix bool) {
	for y := range height {
		in, out := src.pix[y*src.stride:][:width], dst.pix[y*dst.stride:][:width]
		for x := 0; x < width; x += vectorSize {
			part := min(width, vectorSize)
			v := loadPart(in[x:], part)
			if mix {
				v = v.Average(loadPart(out[x:], part))
			}
			storePart(out[x:], v, part)
		}
	}
	archsimd.ClearAVXUpperBits()
}

// addValueAVX2 is [addValue] with vectors.
//
// Parameters: refer to addValue.
func addValueAVX2(dst area[uint8], length int, value, _ int32) {
	more := archsimd.BroadcastUint8x32(uint8(min(max(value, 0), 255)))
	less := archsimd.BroadcastUint8x32(uint8(min(max(-value, 0), 255)))
	for y := range length {
		row := dst.pix[y*dst.stride:][:length]
		storePart(row, loadPart(row, length).AddSaturated(more).SubSaturated(less), length)
	}
	archsimd.ClearAVXUpperBits()
}

// The positions of the lower bytes of 16-bit values, for the two halves of a vector.
var (
	lowBytes  = [16]int8{0, 2, 4, 6, 8, 10, 12, 14, -1, -1, -1, -1, -1, -1, -1, -1}
	highBytes = [16]int8{-1, -1, -1, -1, -1, -1, -1, -1, 0, 2, 4, 6, 8, 10, 12, 14}
)

// toBytes changes 16-bit values to samples. All values must be from 0 to 255.
//
// Parameters:
//   - v: the values.
func toBytes(v archsimd.Uint16x16) archsimd.Uint8x16 {
	low := v.GetLo().AsUint8x16().PermuteOrZero(archsimd.LoadInt8x16Array(&lowBytes))
	return low.Or(v.GetHi().AsUint8x16().PermuteOrZero(archsimd.LoadInt8x16Array(&highBytes)))
}

// predictGradientAVX2 is [predictGradient] with vectors.
//
// Parameters: refer to predictGradient.
func predictGradientAVX2(dst area[uint8], e *edge[uint8], _ int32) {
	left := e.left()
	step := min(e.length, 16)
	for x := 0; x < e.length; x += 16 {
		above := loadPart(e.line[corner+1+x:], step).GetLo().ExtendToUint16().BitsToInt16()
		for y := range e.length {
			change := int16(left[e.length-1-y]) - int16(e.line[corner])
			v := above.Add(archsimd.BroadcastInt16x16(change)).Max(archsimd.Int16x16{}).Min(archsimd.BroadcastInt16x16(255))
			storePart(dst.pix[y*dst.stride+x:], archsimd.Uint8x32{}.SetLo(toBytes(v.ToBits())), step)
		}
	}
	archsimd.ClearAVXUpperBits()
}
