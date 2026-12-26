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

// Ported to Go from libavcodec/wmv2dsp.c, libavcodec/wmv2dec.c and libavcodec/simple_idct.c in FFmpeg 9.1.

package blocks

import "github.com/avsuite-go/ffmpeg/internal/kernel"

// InverseWMV is the inverse transform of Windows Media Video 8.
var InverseWMV = kernel.New(inverseWMV)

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
func inverseWMV(b *Block) {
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

// These are the factors of the transforms with four values: sqrt(2) * cos(i*pi/8), sqrt(2) * sin(i*pi/8) and sqrt(1/2). The scale
// is 1<<12 for the columns and 1<<15 for the rows.
const (
	columnFactor1 = 3784
	columnFactor2 = 1567
	columnFactor3 = 2896
	rowFactor1    = 30274
	rowFactor2    = 12540
	rowFactor3    = 23170
)

// AddWide adds the inverse transform of 8 columns and 4 rows to pixels.
//
// Parameters:
//   - dst, stride: the pixels.
//   - b: the coefficients. The function changes these.
func AddWide(dst []byte, stride int, b *Block) {
	for y := range 4 {
		inverseRow(b[8*y:], w3, w4, 1<<10, 11)
	}
	addColumns4(dst, stride, b, 8)
}

// AddTall adds the inverse transform of 4 columns and 8 rows to pixels.
//
// Parameters: refer to [AddWide].
func AddTall(dst []byte, stride int, b *Block) {
	for y := range 8 {
		inverseRow4(b[8*y:])
	}
	for x := range 4 {
		inverseLine(b[x:], 8, w3, w4, (1<<19)/w4*w4, 20)
		for y := range 8 {
			dst[y*stride+x] = clipByte(int32(dst[y*stride+x]) + int32(b[8*y+x]))
		}
	}
}

// AddSmall adds the inverse transform of 4 columns and 4 rows to pixels.
//
// Parameters: refer to [AddWide].
func AddSmall(dst []byte, stride int, b *Block) {
	for y := range 4 {
		inverseRow4(b[8*y:])
	}
	addColumns4(dst, stride, b, 4)
}

// inverseRow4 transforms a row with four values.
//
// Parameters:
//   - b: the row.
func inverseRow4(b []int16) {
	const shift = 11
	a0, a1, a2, a3 := int32(b[0]), int32(b[1]), int32(b[2]), int32(b[3])
	even0, even1 := (a0+a2)*rowFactor3+1<<(shift-1), (a0-a2)*rowFactor3+1<<(shift-1)
	odd0, odd1 := a1*rowFactor1+a3*rowFactor2, a1*rowFactor2-a3*rowFactor1
	// FFmpeg shifts these without a sign, but the results have only the lower 16 bits.
	b[0], b[1] = int16((even0+odd0)>>shift), int16((even1+odd1)>>shift)
	b[2], b[3] = int16((even1-odd1)>>shift), int16((even0-odd0)>>shift)
}

// addColumns4 transforms columns with four values, and adds them to pixels.
//
// Parameters:
//   - dst, stride, b: refer to [AddWide].
//   - count: the number of columns.
func addColumns4(dst []byte, stride int, b *Block, count int) {
	const shift = 17
	for x := range count {
		a0, a1, a2, a3 := int32(b[x]), int32(b[8+x]), int32(b[16+x]), int32(b[24+x])
		even0, even1 := (a0+a2)*columnFactor3+1<<(shift-1), (a0-a2)*columnFactor3+1<<(shift-1)
		odd0, odd1 := a1*columnFactor1+a3*columnFactor2, a1*columnFactor2-a3*columnFactor1
		for y, v := range [4]int32{even0 + odd0, even1 + odd1, even1 - odd1, even0 - odd0} {
			dst[y*stride+x] = clipByte(int32(dst[y*stride+x]) + v>>shift)
		}
	}
}

// PutWMV predicts a block of 8 by 8 pixels with the longer filters of Windows Media Video 8.
//
// Parameters:
//   - dst, dstStride: gets the pixels.
//   - src, stride: the pixels of the reference. There must be one more pixel before each row and column, and two after them.
//   - at: the position of the block in src.
//   - x: the position to the right in quarters of a pixel.
//   - isHalf: the position down is a half pixel.
func PutWMV(dst []byte, dstStride int, src []byte, stride, at, x int, isHalf bool) {
	var across, down, first [88]byte
	switch {
	case !isHalf && x == 0:
		for y := range 8 {
			copy(dst[y*dstStride:][:8], src[at+y*stride:])
		}
	case !isHalf && x == 2:
		filterWMV(dst, dstStride, src, stride, at, 1, 8)
	case !isHalf: // The mean value of the nearest full pixel and the half pixel.
		filterWMV(across[:], 8, src, stride, at, 1, 8)
		meanPixels(dst, dstStride, src[at+x>>1:], stride, &across)
	case x == 0:
		filterWMV(dst, dstStride, src, stride, at, stride, 8)
	default:
		filterWMV(first[:], 8, src, stride, at-stride, 1, 11)
		if x == 2 {
			filterWMV(dst, dstStride, first[:], 8, 8, 8, 8)
			return
		}
		filterWMV(across[:], 8, first[:], 8, 8, 8, 8)
		filterWMV(down[:], 8, src, stride, at+x>>1, stride, 8)
		meanPixels(dst, dstStride, down[:], 8, &across)
	}
}

// filterWMV calculates the pixels in the middle between two pixels.
//
// Parameters:
//   - dst, dstStride: gets the pixels.
//   - src, stride, at: refer to [PutWMV].
//   - step: the distance between two pixels in the direction of the filter.
//   - rows: the number of rows.
func filterWMV(dst []byte, dstStride int, src []byte, stride, at, step, rows int) {
	for y := range rows {
		out, from := dst[y*dstStride:][:8], at+y*stride
		before, a, b, after := src[from-step:][:8], src[from:][:8], src[from+step:][:8], src[from+2*step:][:8]
		for x := range out {
			out[x] = clipByte((9*(int32(a[x])+int32(b[x])) - int32(before[x]) - int32(after[x]) + 8) >> 4)
		}
	}
}

// meanPixels writes the mean values of two blocks.
//
// Parameters:
//   - dst, dstStride: gets the pixels.
//   - a, stride: the pixels of the first block.
//   - b: the pixels of the second block with eight pixels in a row.
func meanPixels(dst []byte, dstStride int, a []byte, stride int, b *[88]byte) {
	for y := range 8 {
		out, p, q := dst[y*dstStride:][:8], a[y*stride:][:8], b[8*y:][:8]
		for x := range out {
			out[x] = byte((int(p[x]) + int(q[x]) + 1) >> 1)
		}
	}
}
