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

//go:build goexperiment.simd && (amd64 || arm64)

package vp9

import (
	_ "simd/archsimd" // The compiler can then inline the methods of the vectors.

	"github.com/avsuite-go/ffmpeg/internal/pixels"
	"github.com/avsuite-go/ffmpeg/internal/vec"
)

func init() {
	byteKernels.Add(vec.NameAVX2, kernels[uint8]{
		filterBlockAVX2, copyBlockAVX2, addTransformAVX2, addWalsh[uint8, int32], addValueAVX2, filterEdgeAVX2, predictGradientAVX2,
	}, vec.HasAVX2())
	addAssembly() // This is last, because the assembly code is the fastest.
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

// tapPairs has the factors of a filter for two adjacent samples in each vector.
type tapPairs [4]vec.Int8x32

// set changes a filter to vectors. No factor can be 128.
//
// Parameters:
//   - f: the filter.
func (p *tapPairs) set(f *taps) {
	for i := range p {
		p[i] = vec.BroadcastInt16x16(f[2*i]&0xFF | f[2*i+1]<<8).AsInt8x32()
	}
}

// combine applies a filter to pairs of samples. The result has 16-bit values that are not less than zero.
//
// Parameters:
//   - f: the filter.
//   - a, b, c, d: the pairs.
func (f *tapPairs) combine(a, b, c, d vec.Uint8x32) vec.Uint16x16 {
	// The sum of all products can be larger than 16 bits. The sum of these pairs cannot, because each has only one of the two
	// large factors in the middle. TestPartsOfFilters makes sure of this.
	x := a.DotProductPairsSaturated(f[0]).Add(c.DotProductPairsSaturated(f[2]))
	y := b.DotProductPairsSaturated(f[1]).Add(d.DotProductPairsSaturated(f[3]))
	total := x.AddSaturated(y).AddSaturated(vec.BroadcastInt16x16(64))
	return total.ShiftAllRight(7).Max(vec.BroadcastInt16x16(0)).ToBits()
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
	pixels.PrepareSmallVectors() // Go can use SSE instructions to clear the filter.
	var pairs tapPairs
	pairs.set(f)
	part := min(width, vectorSize)
	for x := 0; x < width; x += vectorSize {
		out := pixels.NewView(dst.pix[x:], dst.stride, part, height)
		in := pixels.NewView(src.pix[x:], src.stride, 7*step+vectorSize, height)
		if step == 1 {
			filterRowsAVX2(out, in, dst.stride, src.stride, part, height, &pairs, mix)
		} else {
			filterColumnsAVX2(out, in, dst.stride, src.stride, part, height, &pairs, mix)
		}
	}
	vec.ClearUpperHalves()
}

// finish joins the results for the even and the odd columns and writes them. It does not read or write other samples, because
// a different goroutine can write them.
//
// Parameters:
//   - dst: the output.
//   - at: the position in the output.
//   - even, odd: the results.
//   - width: the number of samples, 32, 16, 8 or 4.
//   - mix: refer to [filterFunc].
func finish(dst pixels.View, at int, even, odd vec.Uint16x16, width int, mix bool) {
	v := even.Or(odd.ShiftAllLeft(8)).AsUint8x32()
	if width == vectorSize {
		if mix {
			v = v.Average(dst.Load32(at))
		}
		dst.Store32(at, v)
		return
	}
	small := v.GetLo()
	if mix {
		small = small.Average(dst.LoadPart(at, width))
	}
	dst.StorePart(at, width, small)
}

// filterRowsAVX2 filters in the horizontal direction. A vector that starts at an even column has the pairs of samples for all
// even columns.
//
// Parameters:
//   - dst, src, width, height, mix: refer to [filterFunc]. The width is not more than 32.
//   - dstStride, srcStride: the distances between two rows.
//   - f: the filter.
func filterRowsAVX2(dst, src pixels.View, dstStride, srcStride, width, height int, f *tapPairs, mix bool) {
	in := 0
	for out := 0; out < height*dstStride; out += dstStride {
		even := f.combine(src.Load32(in), src.Load32(in+2), src.Load32(in+4), src.Load32(in+6))
		odd := f.combine(src.Load32(in+1), src.Load32(in+3), src.Load32(in+5), src.Load32(in+7))
		finish(dst, out, even, odd, width, mix)
		in += srcStride
	}
}

// pairRows joins the samples of two rows to pairs, for the even and the odd columns.
//
// Parameters:
//   - a, b: the rows.
func pairRows(a, b vec.Uint8x32) (even, odd vec.Uint8x32) {
	low := vec.BroadcastUint16x16(0xFF)
	x, y := a.AsUint16x16(), b.AsUint16x16()
	return x.And(low).Or(y.ShiftAllLeft(8)).AsUint8x32(), x.ShiftAllRight(8).Or(y.AndNot(low)).AsUint8x32()
}

// filterColumnsAVX2 filters in the vertical direction. Each pair of rows is for four rows of the output.
//
// Parameters: refer to [filterRowsAVX2].
func filterColumnsAVX2(dst, src pixels.View, dstStride, srcStride, width, height int, f *tapPairs, mix bool) {
	row := func(y int) vec.Uint8x32 { return src.Load32(y * srcStride) }
	last := row(6)
	a0, b0 := pairRows(row(0), row(1))
	a1, b1 := pairRows(row(1), row(2))
	a2, b2 := pairRows(row(2), row(3))
	a3, b3 := pairRows(row(3), row(4))
	a4, b4 := pairRows(row(4), row(5))
	a5, b5 := pairRows(row(5), last)
	in := 7 * srcStride
	for out := 0; out < height*dstStride; out += dstStride {
		next := src.Load32(in)
		a6, b6 := pairRows(last, next)
		finish(dst, out, f.combine(a0, a2, a4, a6), f.combine(b0, b2, b4, b6), width, mix)
		a0, a1, a2, a3, a4, a5 = a1, a2, a3, a4, a5, a6
		b0, b1, b2, b3, b4, b5 = b1, b2, b3, b4, b5, b6
		last = next
		in += srcStride
	}
}

// copyBlockAVX2 is [copyBlock] with vectors.
//
// Parameters: refer to copyBlock.
func copyBlockAVX2(dst, src area[uint8], width, height int, mix bool) {
	pixels.PrepareSmallVectors()
	in, out := pixels.NewView(src.pix, src.stride, width, height), pixels.NewView(dst.pix, dst.stride, width, height)
	if width < vectorSize {
		for y := range height {
			v := in.LoadPart(y*src.stride, width)
			if mix {
				v = v.Average(out.LoadPart(y*dst.stride, width))
			}
			out.StorePart(y*dst.stride, width, v)
		}
		return
	}
	for y := range height {
		for x := 0; x < width; x += vectorSize {
			v := in.Load32(y*src.stride + x)
			if mix {
				v = v.Average(out.Load32(y*dst.stride + x))
			}
			out.Store32(y*dst.stride+x, v)
		}
	}
	vec.ClearUpperHalves()
}

// addValueAVX2 is [addValue] with vectors.
//
// Parameters: refer to addValue.
func addValueAVX2(dst area[uint8], length int, value, _ int32) {
	pixels.PrepareSmallVectors()
	more, less := uint8(min(max(value, 0), 255)), uint8(min(max(-value, 0), 255))
	out, end := pixels.NewView(dst.pix, dst.stride, length, length), length*dst.stride
	if length < vectorSize {
		a, b := vec.BroadcastUint8x16(more), vec.BroadcastUint8x16(less)
		for at := 0; at < end; at += dst.stride {
			out.StorePart(at, length, out.LoadPart(at, length).AddSaturated(a).SubSaturated(b))
		}
		return
	}
	a, b := vec.BroadcastUint8x32(more), vec.BroadcastUint8x32(less)
	for at := 0; at < end; at += dst.stride {
		out.Store32(at, out.Load32(at).AddSaturated(a).SubSaturated(b))
	}
	vec.ClearUpperHalves()
}

// predictGradientAVX2 is [predictGradient] with vectors.
//
// Parameters: refer to predictGradient.
func predictGradientAVX2(dst area[uint8], e *edge[uint8], _ int32) {
	left, line := e.left(), pixels.NewView(e.line[corner+1:], 0, e.length, 1)
	part := min(e.length, 16)
	out := pixels.NewView(dst.pix, dst.stride, e.length, e.length)
	for x := 0; x < e.length; x += part {
		above := line.LoadPart(x, part).ExtendToUint16().BitsToInt16()
		for y := range e.length {
			change := int16(left[e.length-1-y]) - int16(e.line[corner])
			out.StorePart(y*dst.stride+x, part, pixels.LimitToBytes(above.Add(vec.BroadcastInt16x16(change))))
		}
	}
	vec.ClearUpperHalves()
}
