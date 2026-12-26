// Vector code for the comparison of blocks
// Copyright (c) 2000, 2001 Fabrice Bellard
// Copyright (c) 2002-2004 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libavcodec/me_cmp.c and libavcodec/mpegvideoencdsp.c in FFmpeg 9.1.

//go:build goexperiment.simd && (amd64 || arm64)

package mpegenc

import (
	_ "simd/archsimd" // The compiler can then inline the methods of the vectors.

	"github.com/avsuite-go/ffmpeg/internal/pixels"
	"github.com/avsuite-go/ffmpeg/internal/vec"
)

func init() {
	hasAVX2 := vec.HasAVX2()
	addPixels16.Add(vec.NameAVX2, sumPixelsAVX2, hasAVX2)
	square16.Add(vec.NameAVX2, sumSquaresAVX2, hasAVX2)
	sad16.Add(vec.NameAVX2, newSADAVX2(16), hasAVX2)
	sad8.Add(vec.NameAVX2, newSADAVX2(8), hasAVX2)
	sse16.Add(vec.NameAVX2, newSSEAVX2(16), hasAVX2)
	sse8.Add(vec.NameAVX2, newSSEAVX2(8), hasAVX2)
	for size, width := range []int{16, 8} {
		for position := range 4 {
			halfSADs[size][position].Add(vec.NameAVX2, newHalfSADAVX2(width, position), hasAVX2)
		}
	}
	addAssembly() // This is last, because the assembly code is the fastest.
}

// The compiler must not put the functions that make kernels in the init function. Then, the kernels are slow, because the
// compiler does not inline functions in a large function.

// newHalfSADAVX2 makes the vector version of a function in [halfSADs].
//
// Parameters: refer to [newHalfSAD].
//
//go:noinline
func newHalfSADAVX2(width, position int) halfSAD {
	right, down, rows := position&1, position>>1, 16/width
	return func(a, b []byte, stride, height int) int {
		pixels.PrepareSmallVectors()
		in, other := pixels.NewView(b, stride, width+right, height+down), pixels.NewView(a, stride, width, height)
		up, below := vec.BroadcastUint8x16(0), down*stride
		sum := vec.BroadcastUint64x2(0)
		for at, end, step := 0, height*stride, rows*stride; at < end; at += step {
			group := in.LoadGroup(at, stride, width)
			if position == 3 {
				group = pixels.Mean4(group, in.LoadGroup(at+1, stride, width), in.LoadGroup(at+below, stride, width), in.LoadGroup(at+below+1, stride, width), up)
			} else if position != 0 {
				group = group.Average(in.LoadGroup(at+right+below, stride, width))
			}
			sum = sum.Add(other.LoadGroup(at, stride, width).SumOf8AbsDiff(group))
		}
		return int(sum.GetElem(0) + sum.GetElem(1))
	}
}

// newSADAVX2 makes the vector version of [sad].
//
// Parameters:
//   - width: the number of columns.
//
//go:noinline
func newSADAVX2(width int) func(a, b []byte, stride, height int) int {
	rows := 16 / width
	return func(a, b []byte, stride, height int) int {
		pixels.PrepareSmallVectors()
		p, q := pixels.NewView(a, stride, width, height), pixels.NewView(b, stride, width, height)
		sum := vec.BroadcastUint64x2(0)
		for at, end, step := 0, height*stride, rows*stride; at < end; at += step {
			sum = sum.Add(p.LoadGroup(at, stride, width).SumOf8AbsDiff(q.LoadGroup(at, stride, width)))
		}
		return int(sum.GetElem(0) + sum.GetElem(1))
	}
}

// newSSEAVX2 makes the vector version of [sse].
//
// Parameters:
//   - width: the number of columns.
//
//go:noinline
func newSSEAVX2(width int) func(a, b []byte, stride, height int) int {
	rows := 16 / width
	return func(a, b []byte, stride, height int) int {
		pixels.PrepareSmallVectors()
		p, q := pixels.NewView(a, stride, width, height), pixels.NewView(b, stride, width, height)
		sum := vec.BroadcastInt32x8(0)
		for at, end, step := 0, height*stride, rows*stride; at < end; at += step {
			d := p.LoadGroup(at, stride, width).ExtendToUint16().Sub(q.LoadGroup(at, stride, width).ExtendToUint16()).AsInt16x16()
			sum = sum.Add(d.DotProductPairs(d))
		}
		return addLanes(sum)
	}
}

// addLanes adds the values in a vector. It also prepares the processor for code without wide vectors.
//
// Parameters:
//   - v: the values.
func addLanes(v vec.Int32x8) int {
	half := v.GetLo().Add(v.GetHi())
	vec.ClearUpperHalves()
	return int(half.GetElem(0) + half.GetElem(1) + half.GetElem(2) + half.GetElem(3))
}

// sumPixelsAVX2 is [sumPixels] with vectors.
//
// Parameters: refer to sumPixels.
func sumPixelsAVX2(src []byte, stride int) int {
	pixels.PrepareSmallVectors()
	in, zero := pixels.NewView(src, stride, 16, 16), vec.BroadcastUint8x16(0)
	sum := vec.BroadcastUint64x2(0)
	for y := range 16 {
		sum = sum.Add(in.Load16(y * stride).SumOf8AbsDiff(zero))
	}
	return int(sum.GetElem(0) + sum.GetElem(1))
}

// sumSquaresAVX2 is [sumSquares] with vectors.
//
// Parameters: refer to sumSquares.
func sumSquaresAVX2(src []byte, stride int) int {
	in, sum := pixels.NewView(src, stride, 16, 16), vec.BroadcastInt32x8(0)
	for y := range 16 {
		v := in.Load16(y * stride).ExtendToUint16().AsInt16x16()
		sum = sum.Add(v.DotProductPairs(v))
	}
	return addLanes(sum)
}
