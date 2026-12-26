// H.264 video decoder: vector code for the strengths of the deblocking filter
// Copyright (c) 2003 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libavcodec/h264_loopfilter.c and h264_slice.c in FFmpeg 9.1.

//go:build goexperiment.simd

package h264

import (
	"encoding/binary"
	"simd/archsimd"
	"unsafe"

	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() { findStrengths.Add("avx2", findStrengthsAVX2, archsimd.X86.AVX2()) }

// swapOrder exchanges the rows and the columns of 4x4 bytes.
var swapOrder = [16]int8{0, 4, 8, 12, 1, 5, 9, 13, 2, 6, 10, 14, 3, 7, 11, 15}

// motionRow has the motion of four adjacent blocks.
type motionRow struct {
	vectors    [2]archsimd.Int16x8
	references [2]archsimd.Uint32x4
}

// loadMotion reads the motion of four blocks.
//
// Parameters:
//   - b: the blocks.
//   - at: the position of the first one.
func loadMotion(b *blockData, at int) (r motionRow) {
	r.vectors[0] = archsimd.LoadInt16x8Array((*[8]int16)(unsafe.Pointer((*[4]vector)(b.vectors[0][at:]))))
	r.vectors[1] = archsimd.LoadInt16x8Array((*[8]int16)(unsafe.Pointer((*[4]vector)(b.vectors[1][at:]))))
	r.references[0] = archsimd.LoadInt32x4Array((*[4]int32)(b.references[0][at:])).ToBits()
	r.references[1] = archsimd.LoadInt32x4Array((*[4]int32)(b.references[1][at:])).ToBits()
	return r
}

// differ compares the motion of four pairs of blocks. An element of the result is zero if the motion is almost the same.
//
// Parameters:
//   - a, b: the vectors.
//   - r, s: the references.
//   - most: the largest differences of the vectors.
func differ(a, b archsimd.Int16x8, r, s archsimd.Uint32x4, most archsimd.Uint16x8) archsimd.Uint32x4 {
	return a.SubSaturated(b).Abs().ToBits().SubSaturated(most).AsUint32x4().Or(r.Xor(s))
}

// strengthRow returns the strengths of the edges between two rows of blocks, with one byte for each.
//
// Parameters:
//   - b: the blocks.
//   - i, j: the positions of the first blocks.
//   - most: refer to [differ].
//   - hasLists: refer to [findStrengthsPlain].
func strengthRow(b *blockData, i, j int, most archsimd.Uint16x8, hasLists bool) uint32 {
	x, y := loadMotion(b, i), loadMotion(b, j)
	zero := archsimd.BroadcastUint32x4(0)
	same := differ(x.vectors[0], y.vectors[0], x.references[0], y.references[0], most)
	// A block that does not use the first list can have all values in its vector.
	unused := x.references[0].And(y.references[0]).Equal(archsimd.BroadcastUint32x4(1<<32 - 1)).ToInt32x4().ToBits()
	same = same.AndNot(unused)
	if hasLists {
		same = same.Or(differ(x.vectors[1], y.vectors[1], x.references[1], y.references[1], most))
		other := differ(x.vectors[0], y.vectors[1], x.references[0], y.references[1], most).
			Or(differ(x.vectors[1], y.vectors[0], x.references[1], y.references[0], most))
		same = same.Equal(zero).ToInt32x4().ToBits().Or(other.Equal(zero).ToInt32x4().ToBits())
	} else {
		same = same.Equal(zero).ToInt32x4().ToBits()
	}
	// The first byte of each element goes to the first four bytes.
	moved := ^same.AsUint8x16().PermuteOrZero(archsimd.LoadInt8x16Array(&swapOrder)).AsUint32x4().GetElem(0) & 0x01010101
	counts := binary.LittleEndian.Uint32(b.counts[i:]) | binary.LittleEndian.Uint32(b.counts[j:])
	const low = 0x7F7F7F7F
	coded := ((counts&low + low) | counts) >> 7 & 0x01010101 // Each byte is 1 if the count is not zero.
	return coded<<1 | moved&^coded
}

// findStrengthsAVX2 is [findStrengthsPlain] with vectors.
//
// Parameters: refer to findStrengthsPlain.
func findStrengthsAVX2(b *blockData, most int, hasLists bool, to *strengthTable) {
	pixels.PrepareSmallVectors()
	limits := archsimd.BroadcastUint32x4(uint32(most-1)<<16 | 3).AsUint16x8()
	var columns [4]uint32
	for y := range columns {
		at := cacheFirst + y*cacheWidth
		binary.LittleEndian.PutUint32(to[0][y][:], strengthRow(b, at, at-cacheWidth, limits, hasLists))
		columns[y] = strengthRow(b, at, at-1, limits, hasLists)
	}
	// The result for the edges between columns has one row for each edge.
	archsimd.LoadUint32x4Array(&columns).AsUint8x16().PermuteOrZero(archsimd.LoadInt8x16Array(&swapOrder)).
		StoreArray((*[16]uint8)(unsafe.Pointer(&to[1])))
}
