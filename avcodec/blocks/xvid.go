// The inverse transform of Xvid
// Copyright (C) 2006-2011 Xvid Solutions GmbH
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

// Ported to Go from libavcodec/xvididct.c in FFmpeg 9.1.

package blocks

import "github.com/avsuite-go/ffmpeg/internal/kernel"

// InverseXvid is the inverse transform of the encoder Xvid. The result is not always equal to that of [Inverse], and an encoder and
// a decoder must have the same one.
var InverseXvid = kernel.New(inverseXvid)

// These are the numbers of fraction bits that each step removes.
const (
	xvidRowShift    = 11
	xvidColumnShift = 6
)

// xvidRow has the factors and the rounding for a row.
type xvidRow struct {
	factors [7]int32 // For the index i, the factor is that of the cosine of (i+1)*pi/16.
	round   int32
}

// xvidRows has the properties of the rows. Rows at the same distance from the middle have the same factors.
var xvidRows = func() (rows [8]xvidRow) {
	middle := [7]int32{22725, 21407, 19266, 16384, 12873, 8867, 4520}
	first := [7]int32{31521, 29692, 26722, 22725, 17855, 12299, 6270}
	second := [7]int32{29692, 27969, 25172, 21407, 16819, 11585, 5906}
	third := [7]int32{26722, 25172, 22654, 19266, 15137, 10426, 5315}
	return [8]xvidRow{
		{middle, 65536}, {first, 3597}, {second, 2260}, {third, 1203}, {middle, 0}, {third, 120}, {second, 512}, {first, 512},
	}
}()

// inverseXvid calculates the differences of the pixels from the coefficients.
//
// Parameters:
//   - b: the block.
func inverseXvid(b *Block) {
	last := 0
	for y := range xvidRows {
		if xvidRows[y].transform((*[8]int16)(b[8*y:])) {
			last = y
		}
	}
	// A row can keep a small mean value. FFmpeg does not use it if a shorter column transform is sufficient.
	if last < 4 {
		clear(b[8*max(last+1, 3):])
	}
	for x := range 8 {
		xvidColumn((*[57]int16)(b[x:]))
	}
}

// transform transforms a row. It tells if the row has a result that is not zero.
//
// Parameters:
//   - v: the coefficients.
func (r *xvidRow) transform(v *[8]int16) bool {
	w := &r.factors
	if v[1]|v[2]|v[3]|v[4]|v[5]|v[6]|v[7] == 0 {
		mean := (w[3]*int32(v[0]) + r.round) >> xvidRowShift
		if mean == 0 {
			return false // This keeps the small mean value, as in FFmpeg.
		}
		for i := range v {
			v[i] = int16(mean)
		}
		return true
	}
	c0, c1, c2, c3 := int32(v[0]), int32(v[1]), int32(v[2]), int32(v[3])
	c4, c5, c6, c7 := int32(v[4]), int32(v[5]), int32(v[6]), int32(v[7])
	mean, other := w[3]*c0+r.round, w[3]*c4
	even := [4]int32{
		mean + w[1]*c2 + other + w[5]*c6,
		mean + w[5]*c2 - other - w[1]*c6,
		mean - w[5]*c2 - other + w[1]*c6,
		mean - w[1]*c2 + other - w[5]*c6,
	}
	odd := [4]int32{
		w[0]*c1 + w[2]*c3 + w[4]*c5 + w[6]*c7,
		w[2]*c1 - w[6]*c3 - w[0]*c5 - w[4]*c7,
		w[4]*c1 - w[0]*c3 + w[6]*c5 + w[2]*c7,
		w[6]*c1 - w[4]*c3 + w[2]*c5 - w[0]*c7,
	}
	for i, a := range even {
		v[i], v[7-i] = int16((a+odd[i])>>xvidRowShift), int16((a-odd[i])>>xvidRowShift)
	}
	return true
}

// xvidScale multiplies a number and removes 16 bits. The result has the same rounding as the SIMD instructions in Xvid.
//
// Parameters:
//   - factor, v: the numbers.
func xvidScale(factor, v int32) int32 { return factor * v >> 16 }

// xvidColumn transforms a column.
//
// Parameters:
//   - v: the coefficients. The distance between two of them is 8.
func xvidColumn(v *[57]int16) {
	// These are the tangents of pi/16, 2*pi/16 and 3*pi/16, and one half of the square root of 2.
	const tangent1, tangent2, tangent3, root = 0x32EC, 0x6A0A, 0xAB0E, 0x5A82
	c0, c1, c2, c3 := int32(v[0]), int32(v[8]), int32(v[16]), int32(v[24])
	c4, c5, c6, c7 := int32(v[32]), int32(v[40]), int32(v[48]), int32(v[56])

	sum17, difference17 := xvidScale(tangent1, c7)+c1, xvidScale(tangent1, c1)-c7
	sum35, difference35 := xvidScale(tangent3, c5)+c3, xvidScale(tangent3, c3)-c5
	odd0, odd3 := sum17+sum35, difference17-difference35
	a, b := sum17-sum35, difference17+difference35
	odd1, odd2 := 2*xvidScale(root, a+b), 2*xvidScale(root, a-b)

	sum26, difference26 := xvidScale(tangent2, c6)+c2, xvidScale(tangent2, c2)-c6
	even0, even3 := c0+c4+sum26, c0+c4-sum26
	even1, even2 := c0-c4+difference26, c0-c4-difference26

	v[0], v[56] = int16((even0+odd0)>>xvidColumnShift), int16((even0-odd0)>>xvidColumnShift)
	v[8], v[48] = int16((even1+odd1)>>xvidColumnShift), int16((even1-odd1)>>xvidColumnShift)
	v[16], v[40] = int16((even2+odd2)>>xvidColumnShift), int16((even2-odd2)>>xvidColumnShift)
	v[24], v[32] = int16((even3+odd3)>>xvidColumnShift), int16((even3-odd3)>>xvidColumnShift)
}
