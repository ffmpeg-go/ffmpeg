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
	"encoding/binary"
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
}

// The code uses groups of 16 pixels. A group is one row of a block with 16 columns, or two rows of a block with 8 columns.
// The number of rows in a block with 8 columns is always even.

// loadGroup reads a group of pixels.
//
// Parameters:
//   - src: the pixels.
//   - stride: the distance between two rows.
//   - width: the number of columns, 16 or 8.
func loadGroup(src []byte, stride, width int) archsimd.Uint8x16 {
	if width == 16 {
		return archsimd.LoadUint8x16(src)
	}
	return loadRow8(src).SetElem(1, binary.LittleEndian.Uint64(src[stride:])).AsUint8x16()
}

// loadRow8 reads eight pixels.
//
// Parameters:
//   - src: the pixels.
func loadRow8(src []byte) archsimd.Uint64x2 {
	return archsimd.Uint64x2{}.SetElem(0, binary.LittleEndian.Uint64(src))
}

// storeGroup writes a group of pixels. Refer to [loadGroup].
//
// Parameters:
//   - dst: gets the pixels.
//   - v: the group.
//   - stride, width: refer to loadGroup.
func storeGroup(dst []byte, v archsimd.Uint8x16, stride, width int) {
	if width == 16 {
		v.Store(dst)
		return
	}
	binary.LittleEndian.PutUint64(dst, v.AsUint64x2().GetElem(0))
	binary.LittleEndian.PutUint64(dst[stride:], v.AsUint64x2().GetElem(1))
}

// groups has all groups of a block.
type groups [16]archsimd.Uint8x16

// load reads a block that moves by half pixels.
//
// Parameters:
//   - src, stride, width: refer to [loadGroup].
//   - count: the number of groups.
//   - position: refer to [halfPels].
//   - down: true to round down.
func (g *groups) load(src []byte, stride, width, count, position int, down bool) {
	// The average rounds up. The average of the inverted pixels rounds down.
	flip := archsimd.Uint8x16{}
	if down {
		flip = archsimd.BroadcastUint8x16(0xFF)
	}
	step, next := 16/width*stride, position&1+position>>1*stride
	switch position {
	case 0:
		for i := range g[:count] {
			g[i] = loadGroup(src[i*step:], stride, width)
		}
	case 3:
		one := archsimd.BroadcastUint8x16(1)
		for i := range g[:count] {
			at := src[i*step:]
			a, b := loadGroup(at, stride, width).Xor(flip), loadGroup(at[1:], stride, width).Xor(flip)
			c, d := loadGroup(at[stride:], stride, width).Xor(flip), loadGroup(at[next:], stride, width).Xor(flip)
			first, second := a.Average(b), c.Average(d)
			// The average of the averages is one too large if they are different in the lowest bit and one of them is not exact.
			extra := a.Xor(b).Or(c.Xor(d)).And(first.Xor(second)).And(one)
			g[i] = first.Average(second).Sub(extra).Xor(flip)
		}
	default:
		for i := range g[:count] {
			at := src[i*step:]
			g[i] = loadGroup(at, stride, width).Xor(flip).Average(loadGroup(at[next:], stride, width).Xor(flip)).Xor(flip)
		}
	}
}

// The compiler must not put the functions that make kernels in the init function. Then, the kernels are slow, because the
// compiler does not inline functions in a large function.

// newHalfPelAVX2 makes the vector version of a function in [halfPels].
//
// Parameters: refer to [newHalfPel].
//
//go:noinline
func newHalfPelAVX2(mode moveMode, width, position int) halfPel {
	rows := 16 / width
	return func(dst, src []byte, stride, height int) {
		var moved groups
		moved.load(src, stride, width, height/rows, position, mode == movePutNoRound)
		for i := range moved[:height/rows] {
			d, v := dst[i*rows*stride:], moved[i]
			if mode == moveAverage {
				v = v.Average(loadGroup(d, stride, width))
			}
			storeGroup(d, v, stride, width)
		}
	}
}

// newHalfSADAVX2 makes the vector version of a function in [halfSADs].
//
// Parameters: refer to [newHalfSAD].
//
//go:noinline
func newHalfSADAVX2(width, position int) halfSAD {
	rows := 16 / width
	return func(a, b []byte, stride, height int) int {
		var moved groups
		moved.load(b, stride, width, height/rows, position, false)
		sum := archsimd.Uint64x2{}
		for i := range moved[:height/rows] {
			sum = sum.Add(loadGroup(a[i*rows*stride:], stride, width).SumOf8AbsDiff(moved[i]))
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
		sum := archsimd.Uint64x2{}
		for y := 0; y < height; y += rows {
			sum = sum.Add(loadGroup(a[y*stride:], stride, width).SumOf8AbsDiff(loadGroup(b[y*stride:], stride, width)))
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
		sum := archsimd.Int32x8{}
		for y := 0; y < height; y += rows {
			p, q := loadGroup(a[y*stride:], stride, width), loadGroup(b[y*stride:], stride, width)
			d := p.ExtendToUint16().AsInt16x16().Sub(q.ExtendToUint16().AsInt16x16())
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
	sum := archsimd.Uint64x2{}
	for y := range 16 {
		sum = sum.Add(archsimd.LoadUint8x16(src[y*stride:]).SumOf8AbsDiff(archsimd.Uint8x16{}))
	}
	return int(sum.GetElem(0) + sum.GetElem(1))
}

// sumSquaresAVX2 is [sumSquares] with vectors.
//
// Parameters: refer to sumSquares.
func sumSquaresAVX2(src []byte, stride int) int {
	sum := archsimd.Int32x8{}
	for y := range 16 {
		v := archsimd.LoadUint8x16(src[y*stride:]).ExtendToUint16().AsInt16x16()
		sum = sum.Add(v.DotProductPairs(v))
	}
	return addLanes(sum)
}

// loadWords reads eight pixels and extends them to 16 bits.
//
// Parameters:
//   - src: the pixels.
func loadWords(src []byte) archsimd.Int16x8 {
	return loadRow8(src).AsUint8x16().ExtendLo8ToUint16().AsInt16x8()
}

// readPixelsAVX2 is [readPixels] with vectors.
//
// Parameters: refer to readPixels.
func readPixelsAVX2(b *block, src []byte, stride int) {
	for y := range 8 {
		loadWords(src[y*stride:]).Store(b[y*8:])
	}
}

// subtractPixelsAVX2 is [subtractPixels] with vectors.
//
// Parameters: refer to subtractPixels.
func subtractPixelsAVX2(d *block, a, b []byte, stride int) {
	for y := range 8 {
		loadWords(a[y*stride:]).Sub(loadWords(b[y*stride:])).Store(d[y*8:])
	}
}

// addPixelsAVX2 is [addPixels] with vectors.
//
// Parameters: refer to addPixels.
func addPixelsAVX2(dst []byte, stride int, b *block) {
	for y := 0; y < 8; y += 2 {
		d := dst[y*stride:]
		v := loadGroup(d, stride, 8).ExtendToUint16().AsInt16x16().AddSaturated(archsimd.LoadInt16x16(b[y*8:]))
		storeGroup(d, pixels.LimitToBytes(v), stride, 8)
	}
	archsimd.ClearAVXUpperBits()
}

// averageBlocksAVX2 is [averageBlocks] with vectors.
//
// Parameters: refer to averageBlocks.
func averageBlocksAVX2(dst []byte, dstStride int, a []byte, aStride int, b []byte, bStride, width, height int, round uint32) {
	flip := archsimd.BroadcastUint8x16(uint8(round) - 1) // Refer to groups.load.
	if width == 16 {
		for y := range height {
			p, q := archsimd.LoadUint8x16(a[y*aStride:]).Xor(flip), archsimd.LoadUint8x16(b[y*bStride:]).Xor(flip)
			p.Average(q).Xor(flip).Store(dst[y*dstStride:])
		}
		return
	}
	for y := range height {
		p, q := loadRow8(a[y*aStride:]).AsUint8x16().Xor(flip), loadRow8(b[y*bStride:]).AsUint8x16().Xor(flip)
		binary.LittleEndian.PutUint64(dst[y*dstStride:], p.Average(q).Xor(flip).AsUint64x2().GetElem(0))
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

// storeRow copies one row of pixels.
//
// Parameters:
//   - dst, src: the rows.
//   - width: the number of pixels, 16 or 8.
func storeRow(dst, src []byte, width int) {
	if width == 16 {
		archsimd.LoadUint8x16(src).Store(dst)
		return
	}
	binary.LittleEndian.PutUint64(dst, binary.LittleEndian.Uint64(src))
}

// lowpassRowsAVX2 is [lowpassRows] with vectors.
//
// Parameters: refer to lowpassRows.
func lowpassRowsAVX2(dst, src []byte, stride, width, height int, round uint32) {
	half := archsimd.BroadcastInt16x16(int16(15 + round))
	var line [3 + 17 + 3 + 16]byte // The vectors are longer than the row.
	var v [8]archsimd.Int16x16
	for y := range height {
		row := src[y*stride:][:width+1]
		storeRow(line[3:], row, width)
		line[3+width] = row[width]
		mirrorEnds(line[:], width)
		for i := range v {
			v[i] = archsimd.LoadUint8x16(line[i:]).ExtendToUint16().AsInt16x16()
		}
		lowpassWords(&v, half).Store(dst[y*16:])
	}
	archsimd.ClearAVXUpperBits()
}

// lowpassColumnsAVX2 is [lowpassColumns] with vectors.
//
// Parameters: refer to lowpassColumns.
func lowpassColumnsAVX2(dst, src []byte, stride, width int, round uint32) {
	half := archsimd.BroadcastInt16x16(int16(15 + round))
	var rows [3 + 17 + 3]archsimd.Int16x16
	for y := range width + 1 {
		row := loadRow8(src[y*stride:]).AsUint8x16()
		if width == 16 {
			row = archsimd.LoadUint8x16(src[y*stride:])
		}
		rows[y+3] = row.ExtendToUint16().AsInt16x16()
	}
	mirrorEnds(rows[:], width)
	for y := range width {
		lowpassWords((*[8]archsimd.Int16x16)(rows[y:]), half).Store(dst[y*16:])
	}
	archsimd.ClearAVXUpperBits()
}
