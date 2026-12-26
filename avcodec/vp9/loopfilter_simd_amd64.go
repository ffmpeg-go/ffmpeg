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
	"math"
	"simd/archsimd"

	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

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
			pixels.LoadColumns(pix[at+i-8:], pix[at+i-8+8*along:], along, v[i:])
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
		pixels.StoreColumns(pix[at-4:], pix[at-4+8*along:], along, v[4:])
	default:
		pixels.StoreColumns(pix[at-8:], pix[at-8+8*along:], along, v[:])
		pixels.StoreColumns(pix[at:], pix[at+8*along:], along, v[8:])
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
	atEdge := pixels.Differences(p1, p0).Max(pixels.Differences(q1, q0))
	most := atEdge.Max(pixels.Differences(p3, p2)).Max(pixels.Differences(p2, p1)).Max(pixels.Differences(q2, q1)).Max(pixels.Differences(q3, q2))
	step := pixels.Differences(p0, q0)
	half := pixels.Differences(p1, q1).AsUint16x8().ShiftAllRight(1).AsUint8x16().And(archsimd.BroadcastUint8x16(0x7F))
	mask := pixels.IsAtMost(most, inside).And(pixels.IsAtMost(step.AddSaturated(step).AddSaturated(half), edge)).And(perWidth(4))
	if pixels.IsEmpty(mask) {
		return 0
	}

	one := archsimd.BroadcastUint8x16(1)
	flat := atEdge.Max(pixels.Differences(p2, p0)).Max(pixels.Differences(q2, q0)).Max(pixels.Differences(p3, p0)).Max(pixels.Differences(q3, q0))
	isFlat := pixels.IsAtMost(flat, one).And(mask).And(perWidth(8))
	changed = 2
	if narrow := mask.AndNot(isFlat); !pixels.IsEmpty(narrow) {
		filterDetails(v, narrow, pixels.IsAtMost(atEdge, high))
	}
	if pixels.IsEmpty(isFlat) {
		return changed
	}

	var wide [16]archsimd.Uint8x16
	isWide := isFlat.And(perWidth(16))
	if !pixels.IsEmpty(isWide) {
		flat = archsimd.Uint8x16{}
		for i := range 4 {
			flat = flat.Max(pixels.Differences(v[i], p0)).Max(pixels.Differences(v[15-i], q0))
		}
		isWide = isWide.And(pixels.IsAtMost(flat, one))
	}
	original := *v
	original[6], original[7], original[8], original[9] = p1, p0, q0, q1
	if !pixels.IsEmpty(isWide) {
		smoothLines(&original, 8, &wide)
	}
	if !pixels.IsEmpty(isFlat.AndNot(isWide)) {
		var short [16]archsimd.Uint8x16
		smoothLines(&original, 4, &short)
		for i := 5; i < 11; i++ {
			v[i] = pixels.Choose(isFlat, short[i], v[i])
		}
		changed = 3
	}
	if !pixels.IsEmpty(isWide) {
		for i := 1; i < 15; i++ {
			v[i] = pixels.Choose(isWide, wide[i], v[i])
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
