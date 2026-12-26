// Inverse transform of Windows Media Video 8
// Copyright (c) 2002 The FFmpeg Project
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

// Ported to Go from libavcodec/wmv2dsp.c in FFmpeg 9.1.

package mpegenc

import "github.com/avsuite-go/ffmpeg/internal/kernel"

// wmvTransform is the inverse transform of Windows Media Video 8.
var wmvTransform = kernel.New(inverseWMV)

// These are the factors of the transform: 2048 * sqrt(2) * cos(i*pi/16).
const (
	wmvFactor1 = 2841
	wmvFactor2 = 2676
	wmvFactor3 = 2408
	wmvFactor4 = 2048
	wmvFactor5 = 1609
	wmvFactor6 = 1108
	wmvFactor7 = 565
)

// inverseWMV calculates the differences of the pixels from the coefficients.
//
// Parameters:
//   - b: the block.
func inverseWMV(b *block) {
	for y := range 8 {
		row := (*[8]int16)(b[8*y:])
		var in [8]int32
		for i, v := range row {
			in[i] = int32(v)
		}
		out := wmvRotate(&in, 0, 0)
		wmvJoin(&out, 8, func(i int, v int32) { row[i] = int16(v) })
	}
	for x := range 8 {
		column := (*[57]int16)(b[x:])
		var in [8]int32
		for i := range in {
			in[i] = int32(column[8*i])
		}
		out := wmvRotate(&in, 4, 3)
		wmvJoin(&out, 14, func(i int, v int32) { column[8*i] = int16(v) })
	}
}

// wmvRotate does the first step of the transform for a row or a column.
//
// Parameters:
//   - b: the row or the column.
//   - round, shift: the function adds round to the results and divides them by a power of two.
func wmvRotate(b *[8]int32, round int32, shift uint) [8]int32 {
	return [8]int32{
		(wmvFactor4*b[0] + wmvFactor4*b[4]) >> shift,
		(wmvFactor1*b[1] + wmvFactor7*b[7] + round) >> shift,
		(wmvFactor2*b[2] + wmvFactor6*b[6] + round) >> shift,
		(wmvFactor3*b[5] - wmvFactor5*b[3] + round) >> shift,
		(wmvFactor4*b[0] - wmvFactor4*b[4]) >> shift,
		(wmvFactor5*b[5] + wmvFactor3*b[3] + round) >> shift,
		(wmvFactor6*b[2] - wmvFactor2*b[6] + round) >> shift,
		(wmvFactor7*b[1] - wmvFactor1*b[7] + round) >> shift,
	}
}

// wmvJoin does the last step of the transform for a row or a column.
//
// Parameters:
//   - a: the result of [wmvRotate].
//   - shift: the function divides the results by this power of two.
//   - set: gets the index and the value of each result.
func wmvJoin(a *[8]int32, shift uint, set func(i int, v int32)) {
	const root = 181 // 256 / sqrt(2)
	first := (root*(a[1]-a[5]+a[7]-a[3]) + 128) >> 8
	second := (root*(a[1]-a[5]-a[7]+a[3]) + 128) >> 8
	even := [4]int32{a[0] + a[2], a[4] + a[6], a[4] - a[6], a[0] - a[2]}
	odd := [4]int32{a[1] + a[5], first, second, a[7] + a[3]}
	round := int32(1) << (shift - 1)
	for i := range even {
		set(i, (even[i]+odd[i]+round)>>shift)
		set(7-i, (even[i]-odd[i]+round)>>shift)
	}
}
