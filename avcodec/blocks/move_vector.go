// Vector code for the movement of blocks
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

// Ported to Go from libavcodec/hpeldsp.c and libavcodec/qpeldsp.c in FFmpeg 9.1.

//go:build goexperiment.simd && (amd64 || arm64)

package blocks

import (
	_ "simd/archsimd" // The compiler can then inline the methods of the vectors.

	"github.com/avsuite-go/ffmpeg/internal/pixels"
	"github.com/avsuite-go/ffmpeg/internal/vec"
)

func init() {
	hasAVX2 := vec.HasAVX2()
	averageBlock.Add(vec.NameAVX2, averageBlocksAVX2, hasAVX2)
	filterRows.Add(vec.NameAVX2, lowpassRowsAVX2, hasAVX2)
	filterColumns.Add(vec.NameAVX2, lowpassColumnsAVX2, hasAVX2)
	for size, width := range []int{16, 8} {
		for position := range 4 {
			for mode := range Modes {
				HalfPels[mode][size][position].Add(vec.NameAVX2, newHalfPelAVX2(mode, width, position), hasAVX2)
			}
		}
	}
	addMoves() // This is last, because the assembly code is the fastest.
}

// The compiler must not put the functions that make kernels in the init function. Then, the kernels are slow, because the
// compiler does not inline functions in a large function.

// newHalfPelAVX2 makes the vector version of a function in [HalfPels].
//
// Parameters: refer to [newHalfPel].
//
//go:noinline
func newHalfPelAVX2(mode Mode, width, position int) HalfPel {
	right, down, rows := position&1, position>>1, 16/width
	return func(dst, src []byte, stride, height int) {
		pixels.PrepareSmallVectors()
		in, out := pixels.NewView(src, stride, width+right, height+down), pixels.NewView(dst, stride, width, height)
		flip := vec.BroadcastUint8x16(0)
		if mode == PutNoRound {
			flip = vec.BroadcastUint8x16(0xFF)
		}
		below := down * stride
		for at, end, step := 0, height*stride, rows*stride; at < end; at += step {
			group := in.LoadGroup(at, stride, width)
			if position == 3 {
				group = pixels.Mean4(group, in.LoadGroup(at+1, stride, width), in.LoadGroup(at+below, stride, width), in.LoadGroup(at+below+1, stride, width), flip)
			} else if position != 0 {
				group = pixels.Mean2(group, in.LoadGroup(at+right+below, stride, width), flip)
			}
			if mode == Average {
				group = group.Average(out.LoadGroup(at, stride, width))
			}
			out.StoreGroup(at, stride, width, group)
		}
	}
}

// averageBlocksAVX2 is [averageBlocks] with vectors.
//
// Parameters: refer to averageBlocks.
func averageBlocksAVX2(dst []byte, dstStride int, a []byte, aStride int, b []byte, bStride, width, height int, round uint32) {
	pixels.PrepareSmallVectors()
	p, q := pixels.NewView(a, aStride, width, height), pixels.NewView(b, bStride, width, height)
	out, flip := pixels.NewView(dst, dstStride, width, height), vec.BroadcastUint8x16(uint8(round)-1)
	for y := range height {
		if width == 16 {
			out.Store16(y*dstStride, pixels.Mean2(p.Load16(y*aStride), q.Load16(y*bStride), flip))
		} else {
			out.Store8(y*dstStride, pixels.Mean2(p.Load8(y*aStride), q.Load8(y*bStride), flip))
		}
	}
}

// lowpassWords calculates the values in the middle between the values c and d. Refer to [filterLine].
//
// Parameters:
//   - v: the eight values around the position, in their order.
//   - round: the value to add before the shift.
func lowpassWords(v *[8]vec.Int16x16, round vec.Int16x16) vec.Uint8x16 {
	// The factors are 20, -6, 3 and -1.
	sum := v[3].Add(v[4]).Mul(vec.BroadcastInt16x16(20)).Sub(v[2].Add(v[5]).Mul(vec.BroadcastInt16x16(6)))
	sum = sum.Add(v[1].Add(v[6]).Mul(vec.BroadcastInt16x16(3))).Sub(v[0].Add(v[7]))
	return pixels.LimitToBytes(sum.Add(round).ShiftAllRight(5))
}

// rowOrder has the positions of the pixels for one pair of factors in [lowpassRowsAVX2]. Each half of a vector makes eight
// results. The first half contains the pixels from the start of the row, and the second half those from orderShift.
type rowOrder [4][32]int8

// orderShift is the distance between the pixels in the two halves of a vector.
const orderShift = 1

// newRowOrder calculates the positions. The filter uses a mirror of the row for the pixels that are not in it.
//
// Parameters:
//   - width: the number of columns, 16 or 8.
func newRowOrder(width int) (order rowOrder) {
	mirror := func(x int) int8 {
		if x < 0 {
			x = -1 - x
		} else if x > width {
			x = 2*width + 1 - x
		}
		return int8(x)
	}
	for i := range width {
		shift := int8(0)
		if i >= 8 {
			shift = orderShift
		}
		for pair := range order {
			order[pair][2*i], order[pair][2*i+1] = mirror(i-3+2*pair)-shift, mirror(i-2+2*pair)-shift
		}
	}
	return order
}

// rowOrders has the positions for blocks with 16 and 8 columns.
var rowOrders = [Sizes]rowOrder{newRowOrder(16), newRowOrder(8)}

// lowpassRowsAVX2 is [lowpassRows] with vectors.
//
// Parameters: refer to lowpassRows.
func lowpassRowsAVX2(dst, src []byte, stride, width, height int, round uint32) {
	in, out := pixels.NewView(src, stride, width+1, height), pixels.NewView(dst, 16, width, height)
	order := &rowOrders[Size16]
	if width == 8 {
		order = &rowOrders[Size8]
	}
	order0, order1 := vec.LoadInt8x32Array(&order[0]), vec.LoadInt8x32Array(&order[1])
	order2, order3 := vec.LoadInt8x32Array(&order[2]), vec.LoadInt8x32Array(&order[3])
	// Each 16-bit value has the factors for two pixels. The factors are -1, 3, -6, 20, 20, -6, 3 and -1.
	factors0 := vec.BroadcastUint16x16(3<<8 | 0xFF).AsInt8x32()
	factors1 := vec.BroadcastUint16x16(20<<8 | 0xFA).AsInt8x32()
	factors2 := vec.BroadcastUint16x16(0xFA<<8 | 20).AsInt8x32()
	factors3 := vec.BroadcastUint16x16(0xFF<<8 | 3).AsInt8x32()
	half := vec.BroadcastInt16x16(int16(15 + round))
	for y := range height {
		var row vec.Uint8x32
		if width == 16 {
			row = row.SetLo(in.Load16(y * stride)).SetHi(in.Load16(y*stride + orderShift))
		} else {
			row = row.SetLo(in.Load8(y*stride).SetElem(8, src[y*stride+8]))
		}
		sum := row.PermuteOrZeroGrouped(order0).DotProductPairsSaturated(factors0).
			Add(row.PermuteOrZeroGrouped(order1).DotProductPairsSaturated(factors1)).
			Add(row.PermuteOrZeroGrouped(order2).DotProductPairsSaturated(factors2)).
			Add(row.PermuteOrZeroGrouped(order3).DotProductPairsSaturated(factors3))
		v := pixels.LimitToBytes(sum.Add(half).ShiftAllRight(5))
		if width == 16 {
			out.Store16(y*16, v)
		} else {
			out.Store8(y*16, v)
		}
	}
	vec.ClearUpperHalves()
}

// lowpassColumnsAVX2 is [lowpassColumns] with vectors.
//
// Parameters: refer to lowpassColumns.
func lowpassColumnsAVX2(dst, src []byte, stride, width int, round uint32) {
	pixels.PrepareSmallVectors()
	var rows [3 + 17 + 3]vec.Int16x16
	in, out := pixels.NewView(src, stride, width, width+1), pixels.NewView(dst, 16, width, width)
	half := vec.BroadcastInt16x16(int16(15 + round))
	for y := range width + 1 {
		if width == 16 {
			rows[y+3] = in.Load16(y * stride).ExtendToUint16().AsInt16x16()
		} else {
			rows[y+3] = in.Load8(y * stride).ExtendToUint16().AsInt16x16()
		}
	}
	for i := range 3 { // This is [mirrorEnds]. A call of a generic function copies the vectors with slow instructions.
		rows[2-i], rows[width+4+i] = rows[3+i], rows[width+3-i]
	}
	for y := range width {
		v := lowpassWords((*[8]vec.Int16x16)(rows[y:]), half)
		if width == 16 {
			out.Store16(y*16, v)
		} else {
			out.Store8(y*16, v)
		}
	}
	vec.ClearUpperHalves()
}
