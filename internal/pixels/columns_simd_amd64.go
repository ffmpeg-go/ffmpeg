// Vector code for vertical edges and for comparisons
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

package pixels

import (
	"encoding/binary"
	"simd/archsimd"
)

// The positions of the bytes that join two halves of a vector: the first byte of each half, the second byte of each half, and
// so on.
var joinHalves = [16]int8{0, 8, 1, 9, 2, 10, 3, 11, 4, 12, 5, 13, 6, 14, 7, 15}

// InterleaveBytes takes one byte of each vector in turn, for all bytes.
//
// Parameters:
//   - a, b: the vectors.
func InterleaveBytes(a, b archsimd.Uint8x16) (low, high archsimd.Uint8x16) {
	order := archsimd.LoadInt8x16Array(&joinHalves)
	x, y := a.AsUint64x2(), b.AsUint64x2()
	return x.InterleaveLo(y).AsUint8x16().PermuteOrZero(order), x.InterleaveHi(y).AsUint8x16().PermuteOrZero(order)
}

// LoadColumns reads 16 rows with 8 samples and returns the columns. It also reads the 8 samples after them.
//
// Parameters:
//   - upper, lower: the samples of the first and the second group of 8 rows, from the first one.
//   - stride: the distance between two rows.
//   - columns: the output.
func LoadColumns(upper, lower []uint8, stride int, columns []archsimd.Uint8x16) {
	var a, b [8]archsimd.Uint8x16
	for i := range a {
		pix := upper
		if i >= 4 {
			pix = lower
		}
		first := archsimd.LoadUint8x16(pix[2*(i&3)*stride:]).AsUint64x2()
		second := archsimd.LoadUint8x16(pix[(2*(i&3)+1)*stride:]).AsUint64x2()
		a[i] = first.InterleaveLo(second).AsUint8x16().PermuteOrZero(archsimd.LoadInt8x16Array(&joinHalves))
	}
	for i := 0; i < 8; i += 2 {
		x, y := a[i].AsUint16x8(), a[i+1].AsUint16x8()
		b[i], b[i+1] = x.InterleaveLo(y).AsUint8x16(), x.InterleaveHi(y).AsUint8x16()
	}
	for i := 0; i < 8; i += 4 {
		x, y, z, w := b[i].AsUint32x4(), b[i+2].AsUint32x4(), b[i+1].AsUint32x4(), b[i+3].AsUint32x4()
		a[i], a[i+1] = x.InterleaveLo(y).AsUint8x16(), x.InterleaveHi(y).AsUint8x16()
		a[i+2], a[i+3] = z.InterleaveLo(w).AsUint8x16(), z.InterleaveHi(w).AsUint8x16()
	}
	columns = columns[:8]
	for i := range 4 {
		x, y := a[i].AsUint64x2(), a[4+i].AsUint64x2()
		columns[2*i], columns[2*i+1] = x.InterleaveLo(y).AsUint8x16(), x.InterleaveHi(y).AsUint8x16()
	}
}

// StoreColumns is the opposite of [LoadColumns].
//
// Parameters: refer to LoadColumns.
func StoreColumns(upper, lower []uint8, stride int, columns []archsimd.Uint8x16) {
	columns = columns[:8]
	var a, b [8]archsimd.Uint8x16 // The first four vectors are for the first 8 rows.
	for i := range 4 {
		a[i], a[4+i] = InterleaveBytes(columns[2*i], columns[2*i+1])
	}
	for i := 0; i < 8; i += 4 {
		x, y, z, w := a[i].AsUint16x8(), a[i+1].AsUint16x8(), a[i+2].AsUint16x8(), a[i+3].AsUint16x8()
		b[i], b[i+1] = x.InterleaveLo(y).AsUint8x16(), x.InterleaveHi(y).AsUint8x16()
		b[i+2], b[i+3] = z.InterleaveLo(w).AsUint8x16(), z.InterleaveHi(w).AsUint8x16()
	}
	for i := range 8 {
		x, y := b[i>>1&1+i&4].AsUint32x4(), b[i>>1&1+i&4+2].AsUint32x4()
		v := x.InterleaveLo(y)
		if i&1 != 0 {
			v = x.InterleaveHi(y)
		}
		rows, pix := v.AsUint64x2(), upper
		if i >= 4 {
			pix = lower
		}
		binary.LittleEndian.PutUint64(pix[2*(i&3)*stride:], rows.GetElem(0))
		binary.LittleEndian.PutUint64(pix[(2*(i&3)+1)*stride:], rows.GetElem(1))
	}
}

// StoreMiddleColumns is [StoreColumns] for the four columns in the middle. It does not write the other columns.
//
// Parameters: refer to LoadColumns.
func StoreMiddleColumns(upper, lower []uint8, stride int, columns []archsimd.Uint8x16) {
	columns = columns[:8]
	a0, a1 := InterleaveBytes(columns[2], columns[3])
	b0, b1 := InterleaveBytes(columns[4], columns[5])
	first := [2]archsimd.Uint16x8{a0.AsUint16x8(), a1.AsUint16x8()}
	second := [2]archsimd.Uint16x8{b0.AsUint16x8(), b1.AsUint16x8()}
	for i, pix := range [2][]uint8{upper[2:], lower[2:]} {
		view := NewView(pix, stride, 4, 8)
		x, y := first[i].InterleaveLo(second[i]).AsUint32x4(), first[i].InterleaveHi(second[i]).AsUint32x4()
		view.Put4(0, x.GetElem(0))
		view.Put4(stride, x.GetElem(1))
		view.Put4(2*stride, x.GetElem(2))
		view.Put4(3*stride, x.GetElem(3))
		view.Put4(4*stride, y.GetElem(0))
		view.Put4(5*stride, y.GetElem(1))
		view.Put4(6*stride, y.GetElem(2))
		view.Put4(7*stride, y.GetElem(3))
	}
}

// Differences returns the absolute differences.
//
// Parameters:
//   - a, b: the samples.
func Differences(a, b archsimd.Uint8x16) archsimd.Uint8x16 {
	return a.SubSaturated(b).Or(b.SubSaturated(a))
}

// IsAtMost tells which values are not larger than a limit. All bits of a lane are 1 if this is true.
//
// Parameters:
//   - v: the values.
//   - limit: the limits.
func IsAtMost(v, limit archsimd.Uint8x16) archsimd.Uint8x16 {
	return v.SubSaturated(limit).Equal(archsimd.Uint8x16{}).ToInt8x16().ToBits()
}

// IsEmpty tells if all bits are zero.
//
// Parameters:
//   - v: the vector.
func IsEmpty(v archsimd.Uint8x16) bool {
	w := v.AsUint64x2()
	return w.GetElem(0)|w.GetElem(1) == 0
}

// Choose returns the bits of one of two vectors.
//
// Parameters:
//   - mask: the bits that are 1 select a.
//   - a, b: the vectors.
func Choose(mask, a, b archsimd.Uint8x16) archsimd.Uint8x16 { return a.And(mask).Or(b.AndNot(mask)) }
