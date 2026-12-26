// Vector code for the comparison and the movement of blocks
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

// Ported to Go from libavcodec/me_cmp.c, libavcodec/hpeldsp.c, libavcodec/qpeldsp.c, libavcodec/pixblockdsp.c and
// libavcodec/mpegvideoencdsp.c in FFmpeg 9.1.

//go:build goexperiment.simd

package mpegenc

import (
	"simd/archsimd"

	"github.com/ffmpeg-go/ffmpeg/internal/pixels"
)

func init() {
	hasAVX2 := archsimd.X86.AVX2()
	addPixels16.Add("avx2", sumPixelsAVX2, hasAVX2)
	square16.Add("avx2", sumSquaresAVX2, hasAVX2)
	readBlock.Add("avx2", readPixelsAVX2, hasAVX2)
	subtractBlocks.Add("avx2", subtractPixelsAVX2, hasAVX2)
	addBlock.Add("avx2", addPixelsAVX2, hasAVX2)
	averageBlock.Add("avx2", averageBlocksAVX2, hasAVX2)
	filterRows.Add("avx2", lowpassRowsAVX2, hasAVX2)
	filterColumns.Add("avx2", lowpassColumnsAVX2, hasAVX2)
	sad16.Add("avx2", newSADAVX2(16), hasAVX2)
	sad8.Add("avx2", newSADAVX2(8), hasAVX2)
	sse16.Add("avx2", newSSEAVX2(16), hasAVX2)
	sse8.Add("avx2", newSSEAVX2(8), hasAVX2)
	for size, width := range []int{16, 8} {
		for position := range 4 {
			halfSADs[size][position].Add("avx2", newHalfSADAVX2(width, position), hasAVX2)
			for mode := range moveModes {
				halfPels[mode][size][position].Add("avx2", newHalfPelAVX2(mode, width, position), hasAVX2)
			}
		}
	}
	addAssembly() // This is last, because the assembly code is the fastest.
}

// The code uses groups of 16 pixels. A group is one row of a block with 16 columns, or two rows of a block with 8 columns.
// The number of rows in a block with 8 columns is always even.

// loadGroup reads a group of pixels.
//
// Parameters:
//   - v: the block.
//   - at: the distance from the first pixel of the block.
//   - stride: the distance between two rows.
//   - width: the number of columns, 16 or 8.
func loadGroup(v pixels.View, at, stride, width int) archsimd.Uint8x16 {
	if width == 16 {
		return v.Load16(at)
	}
	return v.LoadPair8(at, at+stride)
}

// storeGroup writes a group of pixels.
//
// Parameters:
//   - v, at, stride, width: refer to [loadGroup].
//   - group: the group.
func storeGroup(v pixels.View, at, stride, width int, group archsimd.Uint8x16) {
	if width == 16 {
		v.Store16(at, group)
		return
	}
	v.StorePair8(at, at+stride, group)
}

// mean2 calculates the average of two groups.
//
// Parameters:
//   - a, b: the groups.
//   - flip: zero to round up. If all bits are one, the result is the inverted average of the inverted pixels, which rounds down.
func mean2(a, b, flip archsimd.Uint8x16) archsimd.Uint8x16 {
	return a.Xor(flip).Average(b.Xor(flip)).Xor(flip)
}

// mean4 calculates the average of four groups.
//
// Parameters:
//   - a, b, c, d: the groups.
//   - flip: refer to [mean2].
func mean4(a, b, c, d, flip archsimd.Uint8x16) archsimd.Uint8x16 {
	a, b, c, d = a.Xor(flip), b.Xor(flip), c.Xor(flip), d.Xor(flip)
	first, second := a.Average(b), c.Average(d)
	// The average of the averages is one too large if they are different in the lowest bit and one of them is not exact.
	extra := a.Xor(b).Or(c.Xor(d)).And(first.Xor(second)).And(archsimd.BroadcastUint8x16(1))
	return first.Average(second).Sub(extra).Xor(flip)
}

// The compiler must not put the functions that make kernels in the init function. Then, the kernels are slow, because the
// compiler does not inline functions in a large function.

// newHalfPelAVX2 makes the vector version of a function in [halfPels].
//
// Parameters: refer to [newHalfPel].
//
//go:noinline
func newHalfPelAVX2(mode moveMode, width, position int) halfPel {
	right, down, rows := position&1, position>>1, 16/width
	return func(dst, src []byte, stride, height int) {
		pixels.PrepareSmallVectors()
		in, out := pixels.NewView(src, stride, width+right, height+down), pixels.NewView(dst, stride, width, height)
		flip := archsimd.BroadcastUint8x16(0)
		if mode == movePutNoRound {
			flip = archsimd.BroadcastUint8x16(0xFF)
		}
		below := down * stride
		for at, end, step := 0, height*stride, rows*stride; at < end; at += step {
			group := loadGroup(in, at, stride, width)
			if position == 3 {
				group = mean4(group, loadGroup(in, at+1, stride, width), loadGroup(in, at+below, stride, width), loadGroup(in, at+below+1, stride, width), flip)
			} else if position != 0 {
				group = mean2(group, loadGroup(in, at+right+below, stride, width), flip)
			}
			if mode == moveAverage {
				group = group.Average(loadGroup(out, at, stride, width))
			}
			storeGroup(out, at, stride, width, group)
		}
	}
}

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
		up, below := archsimd.BroadcastUint8x16(0), down*stride
		sum := archsimd.BroadcastUint64x2(0)
		for at, end, step := 0, height*stride, rows*stride; at < end; at += step {
			group := loadGroup(in, at, stride, width)
			if position == 3 {
				group = mean4(group, loadGroup(in, at+1, stride, width), loadGroup(in, at+below, stride, width), loadGroup(in, at+below+1, stride, width), up)
			} else if position != 0 {
				group = group.Average(loadGroup(in, at+right+below, stride, width))
			}
			sum = sum.Add(loadGroup(other, at, stride, width).SumOf8AbsDiff(group))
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
		sum := archsimd.BroadcastUint64x2(0)
		for at, end, step := 0, height*stride, rows*stride; at < end; at += step {
			sum = sum.Add(loadGroup(p, at, stride, width).SumOf8AbsDiff(loadGroup(q, at, stride, width)))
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
		sum := archsimd.BroadcastInt32x8(0)
		for at, end, step := 0, height*stride, rows*stride; at < end; at += step {
			d := loadGroup(p, at, stride, width).ExtendToUint16().Sub(loadGroup(q, at, stride, width).ExtendToUint16()).AsInt16x16()
			sum = sum.Add(d.DotProductPairs(d))
		}
		return addLanes(sum)
	}
}

// addLanes adds the values in a vector. It also prepares the processor for code without wide vectors.
//
// Parameters:
//   - v: the values.
func addLanes(v archsimd.Int32x8) int {
	half := v.GetLo().Add(v.GetHi())
	archsimd.ClearAVXUpperBits()
	return int(half.GetElem(0) + half.GetElem(1) + half.GetElem(2) + half.GetElem(3))
}

// sumPixelsAVX2 is [sumPixels] with vectors.
//
// Parameters: refer to sumPixels.
func sumPixelsAVX2(src []byte, stride int) int {
	pixels.PrepareSmallVectors()
	in, zero := pixels.NewView(src, stride, 16, 16), archsimd.BroadcastUint8x16(0)
	sum := archsimd.BroadcastUint64x2(0)
	for y := range 16 {
		sum = sum.Add(in.Load16(y * stride).SumOf8AbsDiff(zero))
	}
	return int(sum.GetElem(0) + sum.GetElem(1))
}

// sumSquaresAVX2 is [sumSquares] with vectors.
//
// Parameters: refer to sumSquares.
func sumSquaresAVX2(src []byte, stride int) int {
	in, sum := pixels.NewView(src, stride, 16, 16), archsimd.BroadcastInt32x8(0)
	for y := range 16 {
		v := in.Load16(y * stride).ExtendToUint16().AsInt16x16()
		sum = sum.Add(v.DotProductPairs(v))
	}
	return addLanes(sum)
}

// readPixelsAVX2 is [readPixels] with vectors.
//
// Parameters: refer to readPixels.
func readPixelsAVX2(b *block, src []byte, stride int) {
	in := pixels.NewView(src, stride, 8, 8)
	for y := 0; y < 8; y += 2 {
		in.LoadPair8(y*stride, (y+1)*stride).ExtendToUint16().AsInt16x16().StoreArray((*[16]int16)(b[y*8:]))
	}
	archsimd.ClearAVXUpperBits()
}

// subtractPixelsAVX2 is [subtractPixels] with vectors.
//
// Parameters: refer to subtractPixels.
func subtractPixelsAVX2(d *block, a, b []byte, stride int) {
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
func addPixelsAVX2(dst []byte, stride int, b *block) {
	out := pixels.NewView(dst, stride, 8, 8)
	for y := 0; y < 8; y += 2 {
		v := out.LoadPair8(y*stride, (y+1)*stride).ExtendToUint16().AsInt16x16().AddSaturated(archsimd.LoadInt16x16Array((*[16]int16)(b[y*8:])))
		out.StorePair8(y*stride, (y+1)*stride, pixels.LimitToBytes(v))
	}
	archsimd.ClearAVXUpperBits()
}

// averageBlocksAVX2 is [averageBlocks] with vectors.
//
// Parameters: refer to averageBlocks.
func averageBlocksAVX2(dst []byte, dstStride int, a []byte, aStride int, b []byte, bStride, width, height int, round uint32) {
	pixels.PrepareSmallVectors()
	p, q := pixels.NewView(a, aStride, width, height), pixels.NewView(b, bStride, width, height)
	out, flip := pixels.NewView(dst, dstStride, width, height), archsimd.BroadcastUint8x16(uint8(round)-1)
	for y := range height {
		if width == 16 {
			out.Store16(y*dstStride, mean2(p.Load16(y*aStride), q.Load16(y*bStride), flip))
		} else {
			out.Store8(y*dstStride, mean2(p.Load8(y*aStride), q.Load8(y*bStride), flip))
		}
	}
}

// lowpassWords calculates the values in the middle between the values c and d. Refer to [filterLine].
//
// Parameters:
//   - v: the eight values around the position, in their order.
//   - round: the value to add before the shift.
func lowpassWords(v *[8]archsimd.Int16x16, round archsimd.Int16x16) archsimd.Uint8x16 {
	// The factors are 20, -6, 3 and -1.
	sum := v[3].Add(v[4]).Mul(archsimd.BroadcastInt16x16(20)).Sub(v[2].Add(v[5]).Mul(archsimd.BroadcastInt16x16(6)))
	sum = sum.Add(v[1].Add(v[6]).Mul(archsimd.BroadcastInt16x16(3))).Sub(v[0].Add(v[7]))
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
var rowOrders = [blockSizes]rowOrder{newRowOrder(16), newRowOrder(8)}

// lowpassRowsAVX2 is [lowpassRows] with vectors.
//
// Parameters: refer to lowpassRows.
func lowpassRowsAVX2(dst, src []byte, stride, width, height int, round uint32) {
	in, out := pixels.NewView(src, stride, width+1, height), pixels.NewView(dst, 16, width, height)
	order := &rowOrders[size16]
	if width == 8 {
		order = &rowOrders[size8]
	}
	order0, order1 := archsimd.LoadInt8x32Array(&order[0]), archsimd.LoadInt8x32Array(&order[1])
	order2, order3 := archsimd.LoadInt8x32Array(&order[2]), archsimd.LoadInt8x32Array(&order[3])
	// Each 16-bit value has the factors for two pixels. The factors are -1, 3, -6, 20, 20, -6, 3 and -1.
	factors0 := archsimd.BroadcastUint16x16(3<<8 | 0xFF).AsInt8x32()
	factors1 := archsimd.BroadcastUint16x16(20<<8 | 0xFA).AsInt8x32()
	factors2 := archsimd.BroadcastUint16x16(0xFA<<8 | 20).AsInt8x32()
	factors3 := archsimd.BroadcastUint16x16(0xFF<<8 | 3).AsInt8x32()
	half := archsimd.BroadcastInt16x16(int16(15 + round))
	for y := range height {
		var row archsimd.Uint8x32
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
	archsimd.ClearAVXUpperBits()
}

// lowpassColumnsAVX2 is [lowpassColumns] with vectors.
//
// Parameters: refer to lowpassColumns.
func lowpassColumnsAVX2(dst, src []byte, stride, width int, round uint32) {
	pixels.PrepareSmallVectors()
	var rows [3 + 17 + 3]archsimd.Int16x16
	in, out := pixels.NewView(src, stride, width, width+1), pixels.NewView(dst, 16, width, width)
	half := archsimd.BroadcastInt16x16(int16(15 + round))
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
		v := lowpassWords((*[8]archsimd.Int16x16)(rows[y:]), half)
		if width == 16 {
			out.Store16(y*16, v)
		} else {
			out.Store8(y*16, v)
		}
	}
	archsimd.ClearAVXUpperBits()
}
