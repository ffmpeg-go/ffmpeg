// VP9: vector code for the loop filter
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
	"math"
	"simd/archsimd"

	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

// The positions of the bytes that join two halves of a vector: the first byte of each half, the second byte of each half, and
// so on.
var joinHalves = [16]int8{0, 8, 1, 9, 2, 10, 3, 11, 4, 12, 5, 13, 6, 14, 7, 15}

// interleaveBytes takes one byte of each vector in turn, for all bytes.
//
// Parameters:
//   - a, b: the vectors.
func interleaveBytes(a, b archsimd.Uint8x16) (low, high archsimd.Uint8x16) {
	order := archsimd.LoadInt8x16Array(&joinHalves)
	x, y := a.AsUint64x2(), b.AsUint64x2()
	return x.InterleaveLo(y).AsUint8x16().PermuteOrZero(order), x.InterleaveHi(y).AsUint8x16().PermuteOrZero(order)
}

// loadColumns reads 16 rows with 8 samples and returns the columns. It also reads the 8 samples after them.
//
// Parameters:
//   - pix: the samples, from the first one.
//   - stride: the distance between two rows.
//   - columns: the output.
func loadColumns(pix []uint8, stride int, columns []archsimd.Uint8x16) {
	var a, b [8]archsimd.Uint8x16
	for i := range a {
		first := archsimd.LoadUint8x16(pix[2*i*stride:]).AsUint64x2()
		second := archsimd.LoadUint8x16(pix[(2*i+1)*stride:]).AsUint64x2()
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

// storeColumns is the opposite of [loadColumns].
//
// Parameters: refer to loadColumns.
func storeColumns(pix []uint8, stride int, columns []archsimd.Uint8x16) {
	columns = columns[:8]
	var a, b [8]archsimd.Uint8x16 // The first four vectors are for the first 8 rows.
	for i := range 4 {
		a[i], a[4+i] = interleaveBytes(columns[2*i], columns[2*i+1])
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
		rows := v.AsUint64x2()
		binary.LittleEndian.PutUint64(pix[2*i*stride:], rows.GetElem(0))
		binary.LittleEndian.PutUint64(pix[(2*i+1)*stride:], rows.GetElem(1))
	}
}

// filterEdgeAVX2 is [filterEdge] with vectors.
//
// Parameters: refer to edgeKernel.
func filterEdgeAVX2(pix []uint8, at, across, along int, widths *[2]uint8, limits *[2]thresholds, shift uint) {
	reach := 4
	if max(widths[0], widths[1]) == 16 {
		reach = 8
	}
	first := at - reach*across
	last := at + (reach-1)*across + 15*along
	if first < 0 || last+16 > len(pix) {
		filterEdge(pix, at, across, along, widths, limits, shift)
		return
	}

	pixels.PrepareSmallVectors()
	var v [16]archsimd.Uint8x16
	if across == 1 {
		for i := 8 - reach; i < 8+reach; i += 8 {
			loadColumns(pix[at+i-8:], along, v[i:])
		}
	} else {
		for i := 8 - reach; i < 8+reach; i++ {
			v[i] = archsimd.LoadUint8x16(pix[at+(i-8)*across:])
		}
	}
	changed := filterLines(&v, widths, limits)
	switch {
	case changed == 0:
	case across != 1:
		for i := 8 - changed; i < 8+changed; i++ {
			v[i].Store(pix[at+(i-8)*across:])
		}
	case changed <= 4:
		storeColumns(pix[at-4:], along, v[4:])
	default:
		storeColumns(pix[at-8:], along, v[:])
		storeColumns(pix[at:], along, v[8:])
	}
}

// perSegment returns a vector that has the first value in the first 8 lanes and the second value in the other lanes.
//
// Parameters:
//   - a, b: the values.
func perSegment(a, b uint8) archsimd.Uint8x16 {
	const everyByte = math.MaxUint64 / 255
	return archsimd.Uint64x2{}.SetElem(0, uint64(a)*everyByte).SetElem(1, uint64(b)*everyByte).AsUint8x16()
}

// differences returns the absolute differences.
//
// Parameters:
//   - a, b: the samples.
func differences(a, b archsimd.Uint8x16) archsimd.Uint8x16 {
	return a.SubSaturated(b).Or(b.SubSaturated(a))
}

// isAtMost tells which values are not larger than a limit. All bits of a lane are 1 if this is true.
//
// Parameters:
//   - v: the values.
//   - limit: the limits.
func isAtMost(v, limit archsimd.Uint8x16) archsimd.Uint8x16 {
	return v.SubSaturated(limit).Equal(archsimd.Uint8x16{}).ToInt8x16().ToBits()
}

// isEmpty tells if all bits are zero.
//
// Parameters:
//   - v: the vector.
func isEmpty(v archsimd.Uint8x16) bool {
	w := v.AsUint64x2()
	return w.GetElem(0)|w.GetElem(1) == 0
}

// choose returns the bits of one of two vectors.
//
// Parameters:
//   - mask: the bits that are 1 select a.
//   - a, b: the vectors.
func choose(mask, a, b archsimd.Uint8x16) archsimd.Uint8x16 { return a.And(mask).Or(b.AndNot(mask)) }

// filterLines filters 16 lines that cross an edge. It returns the number of samples at each side of the edge that can have new
// values.
//
// Parameters:
//   - v: the samples. The first half is before the edge. Each vector has one sample of each line.
//   - widths, limits: refer to [edgeKernel].
func filterLines(v *[16]archsimd.Uint8x16, widths *[2]uint8, limits *[2]thresholds) (changed int) {
	perWidth := func(width uint8) archsimd.Uint8x16 {
		return perSegment(uint8(-number(widths[0] >= width)), uint8(-number(widths[1] >= width)))
	}
	a, b := &limits[0], &limits[1]
	edge, inside := perSegment(uint8(a.edge), uint8(b.edge)), perSegment(uint8(a.inside), uint8(b.inside))
	high := perSegment(uint8(a.high), uint8(b.high))

	p3, p2, p1, p0, q0, q1, q2, q3 := v[4], v[5], v[6], v[7], v[8], v[9], v[10], v[11]
	atEdge := differences(p1, p0).Max(differences(q1, q0))
	most := atEdge.Max(differences(p3, p2)).Max(differences(p2, p1)).Max(differences(q2, q1)).Max(differences(q3, q2))
	step := differences(p0, q0)
	half := differences(p1, q1).AsUint16x8().ShiftAllRight(1).AsUint8x16().And(archsimd.BroadcastUint8x16(0x7F))
	mask := isAtMost(most, inside).And(isAtMost(step.AddSaturated(step).AddSaturated(half), edge)).And(perWidth(4))
	if isEmpty(mask) {
		return 0
	}

	one := archsimd.BroadcastUint8x16(1)
	flat := atEdge.Max(differences(p2, p0)).Max(differences(q2, q0)).Max(differences(p3, p0)).Max(differences(q3, q0))
	isFlat := isAtMost(flat, one).And(mask).And(perWidth(8))
	changed = 2
	if narrow := mask.AndNot(isFlat); !isEmpty(narrow) {
		filterDetails(v, narrow, isAtMost(atEdge, high))
	}
	if isEmpty(isFlat) {
		return changed
	}

	var wide [16]archsimd.Uint8x16
	isWide := isFlat.And(perWidth(16))
	if !isEmpty(isWide) {
		flat = archsimd.Uint8x16{}
		for i := range 4 {
			flat = flat.Max(differences(v[i], p0)).Max(differences(v[15-i], q0))
		}
		isWide = isWide.And(isAtMost(flat, one))
	}
	original := *v
	original[6], original[7], original[8], original[9] = p1, p0, q0, q1
	if !isEmpty(isWide) {
		smoothLines(&original, 8, &wide)
	}
	if !isEmpty(isFlat.AndNot(isWide)) {
		var short [16]archsimd.Uint8x16
		smoothLines(&original, 4, &short)
		for i := 5; i < 11; i++ {
			v[i] = choose(isFlat, short[i], v[i])
		}
		changed = 3
	}
	if !isEmpty(isWide) {
		for i := 1; i < 15; i++ {
			v[i] = choose(isWide, wide[i], v[i])
		}
		changed = 7
	}
	return changed
}

// filterDetails changes one or two samples at each side of an edge.
//
// Parameters:
//   - v: the samples.
//   - mask: the lines that the function changes.
//   - isSmooth: the lines without details near the edge.
func filterDetails(v *[16]archsimd.Uint8x16, mask, isSmooth archsimd.Uint8x16) {
	// A sample without its half range is a number with a sign. Then all results have the correct limits.
	middle := archsimd.BroadcastUint8x16(128)
	signed := func(x archsimd.Uint8x16) archsimd.Int8x16 { return x.Xor(middle).BitsToInt8() }
	p1, p0, q0, q1 := signed(v[6]), signed(v[7]), signed(v[8]), signed(v[9])
	step := q0.SubSaturated(p0)
	change := p1.SubSaturated(q1).ToBits().AndNot(isSmooth).BitsToInt8()
	change = change.AddSaturated(step).AddSaturated(step).AddSaturated(step).ToBits().And(mask).BitsToInt8()

	// divide returns (x+add)/8 without a sign: 16 stands for zero.
	divide := func(add int8) archsimd.Uint8x16 {
		x := change.AddSaturated(archsimd.BroadcastInt8x16(add)).ToBits().Xor(middle)
		return x.AsUint16x8().ShiftAllRight(3).AsUint8x16().And(archsimd.BroadcastUint8x16(31))
	}
	zero := archsimd.BroadcastUint8x16(16)
	a, b := divide(4), divide(3)
	v[7] = p0.AddSaturated(b.Sub(zero).BitsToInt8()).ToBits().Xor(middle)
	v[8] = q0.SubSaturated(a.Sub(zero).BitsToInt8()).ToBits().Xor(middle)
	outer := a.Average(zero).Sub(zero).And(isSmooth).And(mask).BitsToInt8() // This is (a+1)/2.
	v[6] = p1.AddSaturated(outer).ToBits().Xor(middle)
	v[9] = q1.SubSaturated(outer).ToBits().Xor(middle)
}

// smoothLines is [smooth] with vectors.
//
// Parameters:
//   - v, reach: refer to smooth.
//   - out: the new samples.
func smoothLines(v *[16]archsimd.Uint8x16, reach int, out *[16]archsimd.Uint8x16) {
	// The list has all samples that the filter uses. The first and the last sample are there more than one time.
	var list [32]archsimd.Uint16x16
	const offset = 8
	first, last := v[8-reach].ExtendToUint16(), v[7+reach].ExtendToUint16()
	for i := range reach {
		list[offset+8-2*reach+i], list[offset+8+reach+i] = first, last
	}
	for i := 8 - reach; i < 8+reach; i++ {
		list[offset+i] = v[i].ExtendToUint16()
	}
	start := 8 - reach + 1
	total := archsimd.BroadcastUint16x16(uint16(reach))
	for _, x := range list[offset+start-reach+1 : offset+start+reach] {
		total = total.Add(x)
	}
	for i := start; i < 7+reach; i++ {
		sum := total.Add(list[offset+i])
		if reach == 4 {
			sum = sum.ShiftAllRight(3)
		} else {
			sum = sum.ShiftAllRight(4)
		}
		out[i&15] = pixels.ToBytes(sum)
		total = total.Add(list[offset+i+reach]).Sub(list[offset+i-reach+1])
	}
	archsimd.ClearAVXUpperBits() // The caller clears and copies arrays, and Go uses SSE instructions for this.
}
