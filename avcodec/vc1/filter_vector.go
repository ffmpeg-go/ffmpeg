// Vector versions of the filter for edges in VC-1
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

//go:build goexperiment.simd && (amd64 || arm64)

package vc1

import (
	_ "simd/archsimd" // The compiler can then inline the methods of the vectors.

	"github.com/avsuite-go/ffmpeg/internal/pixels"
	"github.com/avsuite-go/ffmpeg/internal/vec"
)

func init() {
	hasAVX2 := vec.HasAVX2()
	smoothRows.Add(vec.NameAVX2, smoothRowsAVX2, hasAVX2)
	smoothColumns.Add(vec.NameAVX2, smoothColumnsAVX2, hasAVX2)
}

// The positions of the bytes that repeat the third word of each four words, in each half of a vector.
var thirdWords = [32]int8{
	4, 5, 4, 5, 4, 5, 4, 5, 12, 13, 12, 13, 12, 13, 12, 13,
	4, 5, 4, 5, 4, 5, 4, 5, 12, 13, 12, 13, 12, 13, 12, 13,
}

// edgeSize returns the result of the filter that finds the size of an edge. Refer to [smoothColumn].
//
// Parameters:
//   - a, b, c, d: the four pixels.
func edgeSize(a, b, c, d vec.Int16x16) vec.Int16x16 {
	inner := b.Sub(c)
	v := a.Sub(d).ShiftAllLeft(1).Sub(inner).Sub(inner.ShiftAllLeft(2))
	return v.Add(vec.BroadcastInt16x16(4)).ShiftAllRight(3)
}

// smoothWide does the same as [smoothEdge] for 16 positions along the edge. It returns the number to subtract from the pixels
// before the edge, which is also the number to add to the pixels after it.
//
// Parameters:
//   - p: the four pixels before the edge and the four pixels after it.
//   - strength: the quantizer.
func smoothWide(p *[8]vec.Int16x16, strength int32) vec.Int16x16 {
	zero := vec.Int16x16{}
	signed := edgeSize(p[2], p[3], p[4], p[5])
	center := signed.Abs()
	least := edgeSize(p[0], p[1], p[2], p[3]).Abs().Min(edgeSize(p[4], p[5], p[6], p[7]).Abs())
	gap := p[3].Sub(p[4])
	limit := gap.Abs().ShiftAllRight(1)
	isStrong := vec.BroadcastInt16x16(int16(strength)).Greater(center).ToInt16x16().
		And(center.Greater(least).ToInt16x16()).And(limit.Greater(zero).ToInt16x16())
	// The third position of each four tells if the filter is necessary for the others.
	isStrong = isStrong.And(isStrong.AsUint8x32().PermuteOrZeroGrouped(vec.LoadInt8x32Array(&thirdWords)).AsInt16x16())
	hasOtherSign := zero.Greater(signed).ToInt16x16().Xor(zero.Greater(gap).ToInt16x16())
	difference := center.Sub(least)
	change := difference.Add(difference.ShiftAllLeft(2)).ShiftAllRight(3).Min(limit)
	return change.And(isStrong).And(hasOtherSign).MulSign(gap)
}

// smoothRowsAVX2 is the vector version of the function in smoothRows.
//
// Parameters: refer to smoothEdge.
func smoothRowsAVX2(pix []byte, at, stride, width int, strength int32) {
	var p [8]vec.Int16x16
	view := pixels.NewView(pix[at-4*stride:], stride, width, 8)
	for i := range p {
		switch width {
		case 16:
			p[i] = view.Load16(i * stride).ExtendToUint16().AsInt16x16()
		case 8:
			p[i] = view.Load8(i * stride).ExtendToUint16().AsInt16x16()
		default:
			p[i] = view.Load4(i * stride).ExtendToUint16().AsInt16x16()
		}
	}
	change := smoothWide(&p, strength)
	before, after := pixels.ToBytes(p[3].Sub(change).AsUint16x16()), pixels.ToBytes(p[4].Add(change).AsUint16x16())
	switch width {
	case 16:
		view.Store16(3*stride, before)
		view.Store16(4*stride, after)
	case 8:
		view.Store8(3*stride, before)
		view.Store8(4*stride, after)
	default:
		view.Store4(3*stride, before)
		view.Store4(4*stride, after)
	}
	vec.ClearUpperHalves()
}

// smoothColumnsAVX2 is the vector version of the function in smoothColumns.
//
// Parameters: refer to smoothEdge.
func smoothColumnsAVX2(pix []byte, at, stride, height int, strength int32) {
	var p [8]vec.Int16x16
	view := pixels.NewView(pix[at-4:], stride, 8, height)
	rows, half := min(height, 8), 8*stride
	for i := range rows {
		if height == 16 {
			p[i] = view.LoadPair8(i*stride, i*stride+half).ExtendToUint16().AsInt16x16()
		} else {
			p[i] = view.Load8(i * stride).ExtendToUint16().AsInt16x16()
		}
	}
	// Exchange the rows and the columns of the two halves. Each step puts row n+4 between the numbers of row n.
	for range 3 {
		p[0], p[1], p[2], p[3], p[4], p[5], p[6], p[7] = p[0].InterleaveLoGrouped(p[4]), p[0].InterleaveHiGrouped(p[4]),
			p[1].InterleaveLoGrouped(p[5]), p[1].InterleaveHiGrouped(p[5]), p[2].InterleaveLoGrouped(p[6]), p[2].InterleaveHiGrouped(p[6]),
			p[3].InterleaveLoGrouped(p[7]), p[3].InterleaveHiGrouped(p[7])
	}
	change := smoothWide(&p, strength)
	if !pixels.IsEmpty(change.GetLo().Or(change.GetHi()).AsUint8x16()) {
		pairs := p[3].Sub(change).Or(p[4].Add(change).ShiftAllLeft(8)).AsUint16x16()
		storePairs(view, stride, rows, pairs.GetLo())
		if height == 16 {
			view = pixels.NewView(pix[at-4+half:], stride, 8, 8)
			storePairs(view, stride, rows, pairs.GetHi())
		}
	}
	vec.ClearUpperHalves()
}

// storePairs writes the two pixels at the edge.
//
// Parameters:
//   - view, stride: the pixels, from the fourth one before the edge.
//   - rows: the number of rows: 4 or 8.
//   - pairs: the pixels.
func storePairs(view pixels.View, stride, rows int, pairs vec.Uint16x8) {
	view.Put2(3, pairs.GetElem(0))
	view.Put2(stride+3, pairs.GetElem(1))
	view.Put2(2*stride+3, pairs.GetElem(2))
	view.Put2(3*stride+3, pairs.GetElem(3))
	if rows == 4 {
		return
	}
	view.Put2(4*stride+3, pairs.GetElem(4))
	view.Put2(5*stride+3, pairs.GetElem(5))
	view.Put2(6*stride+3, pairs.GetElem(6))
	view.Put2(7*stride+3, pairs.GetElem(7))
}
