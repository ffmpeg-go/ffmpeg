// Transform and loop filter of VP3, Theora, VP5 and VP6
// Copyright (C) 2004 The FFmpeg project
// Copyright (C) 2006 Aurelien Jacobs <aurel@gnuage.org>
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

// Ported to Go from libavcodec/vp3dsp.c and libavcodec/vp5dsp.c in FFmpeg 9.1.

package blocks

import "github.com/avsuite-go/ffmpeg/internal/kernel"

// InverseOn2 is the inverse transform of the older codecs from the company On2. It adds an offset to all results.
var InverseOn2 = kernel.New(inverseOn2)

// These are the constants of the transform: the cosines of multiples of 1/16 of a half circle. The scale is 1<<16.
const (
	cosine1 = 64277
	cosine2 = 60547
	cosine3 = 54491
	cosine4 = 46341
	cosine5 = 36410
	cosine6 = 25080
	cosine7 = 12785
)

// inverseOn2 is the plain version of [InverseOn2].
//
// Parameters:
//   - b: the coefficients. The function writes the pixels to it.
//   - offset: the number to add to the pixels.
func inverseOn2(b *Block, offset int32) {
	for y := 0; y < 64; y += 8 {
		row := (*[8]int16)(b[y:])
		if *row == [8]int16{} {
			continue
		}
		var v [8]int32
		for x := range row {
			v[x] = int32(row[x])
		}
		v = inverseLineOn2(&v, 0)
		for x := range row {
			row[x] = int16(v[x])
		}
	}
	for x := range 8 {
		var v [8]int32
		for y := range v {
			v[y] = int32(b[8*y+x])
		}
		v = inverseLineOn2(&v, 8+offset<<4)
		for y := range v {
			b[8*y+x] = int16(v[y] >> 4)
		}
	}
}

// inverseLineOn2 returns the transform of a row or a column.
//
// Parameters:
//   - v: the coefficients.
//   - round: the number to add to the results.
func inverseLineOn2(v *[8]int32, round int32) [8]int32 {
	times := func(a, cosine int32) int32 { return a * cosine >> 16 }
	a, b := times(v[1], cosine1)+times(v[7], cosine7), times(v[1], cosine7)-times(v[7], cosine1)
	c, d := times(v[3], cosine3)+times(v[5], cosine5), times(v[5], cosine3)-times(v[3], cosine5)
	odd0, odd1, odd2, odd3 := a+c, times(a-c, cosine4), times(b-d, cosine4), b+d
	e, f := times(v[0]+v[4], cosine4)+round, times(v[0]-v[4], cosine4)+round
	g, h := times(v[2], cosine2)+times(v[6], cosine6), times(v[2], cosine6)-times(v[6], cosine2)
	x0, x1, x2, x3 := e+g, f+odd1, f-odd1, e-g
	y1, y2 := odd2+h, odd2-h
	return [8]int32{x0 + odd0, x1 + y1, x1 - y1, x3 + odd3, x3 - odd3, x2 + y2, x2 - y2, x0 - odd0}
}

// WriteOn2 writes the pixels of a block, and clears its coefficients.
//
// Parameters:
//   - dst: gets the pixels.
//   - stride: the distance between two rows in dst.
//   - b: the coefficients.
func WriteOn2(dst []byte, stride int, b *Block) {
	InverseOn2.Best(b, 128)
	Write.Best(dst, stride, b)
	*b = Block{}
}

// AddOn2 is [WriteOn2] for a block that has the differences to the pixels.
//
// Parameters: refer to WriteOn2.
func AddOn2(dst []byte, stride int, b *Block) {
	InverseOn2.Best(b, 0)
	Add.Best(dst, stride, b)
	*b = Block{}
}

// AddMeanOn2 is [AddOn2] for a block that has only the first coefficient. It does not read and clear the others.
//
// Parameters: refer to WriteOn2.
func AddMeanOn2(dst []byte, stride int, b *Block) {
	AddValue.Best(dst, stride, (int32(b[0])+15)>>5)
	b[0] = 0
}

// takeFirstOn2 returns the pixels of a block that has only the first coefficient, which it clears. The result is the same as that of
// [InverseOn2]. This is not so for [AddMeanOn2], which rounds in a different way.
//
// Parameters:
//   - b: the coefficients.
func takeFirstOn2(b *Block) int32 {
	first := int32(b[0]) * cosine4 >> 16
	b[0] = 0
	return (first*cosine4>>16 + 8) >> 4
}

// WriteFirstOn2 is [WriteOn2] for a block that has only the first coefficient.
//
// Parameters: refer to WriteOn2.
func WriteFirstOn2(dst []byte, stride int, b *Block) {
	fill(dst, stride, clipByte(takeFirstOn2(b)+128))
}

// AddFirstOn2 is [AddOn2] for a block that has only the first coefficient.
//
// Parameters: refer to WriteOn2.
func AddFirstOn2(dst []byte, stride int, b *Block) { AddValue.Best(dst, stride, takeFirstOn2(b)) }

// These functions are [FilterEdge] for the edge of a block with the size 8x8. The first parameter starts two pixels before the block. The
// others are the distance between two rows, and the limit.
var (
	FilterLeftOn2  = kernel.New(func(pix []byte, stride int, limit int32) { FilterEdge(pix, 1, stride, 8, limit) })
	FilterAboveOn2 = kernel.New(func(pix []byte, stride int, limit int32) { FilterEdge(pix, stride, 1, 8, limit) })
)

// FilterEdge makes a small step at the edge of two blocks smaller.
//
// Parameters:
//   - pix: the pixels, from the one that is two steps before the edge.
//   - across: the distance between two pixels in the direction across the edge.
//   - along: the distance between two pixels in the direction of the edge.
//   - count: the number of pixels along the edge.
//   - limit: the function makes the largest change if this number is the step. It does not change a step that is two times larger.
func FilterEdge(pix []byte, across, along, count int, limit int32) {
	for i := range count {
		p := pix[i*along:][:3*across+1]
		a, b, c, d := int32(p[0]), int32(p[across]), int32(p[2*across]), int32(p[3*across])
		v := (a - d + 3*(c-b) + 4) >> 3
		size := max(v, -v)
		if size >= 2*limit {
			continue
		}
		size = min(size, 2*limit-size)
		if v < 0 {
			size = -size
		}
		p[across], p[2*across] = clipByte(b+size), clipByte(c-size)
	}
}
