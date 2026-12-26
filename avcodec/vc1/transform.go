// Inverse transforms of VC-1
// Copyright (c) 2006-2007 Konstantin Shishkov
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

// Ported to Go from libavcodec/vc1dsp.c in FFmpeg 9.1.

package vc1

import (
	"github.com/avsuite-go/ffmpeg/avcodec/blocks"
	"github.com/avsuite-go/ffmpeg/internal/kernel"
)

// transforms has the inverse transforms of a stream.
type transforms struct {
	whole func(b *blocks.Block) // The transform of an intra block in its place.

	// These functions add the transform to pixels. The index is a shape. The rows of the coefficients have a distance of eight.
	// The functions in addMean are for blocks that have only the first coefficient.
	add, addMean [shapeCount]func(dst []byte, stride int, b []int16)
}

// These are the transforms of the format. A block has the rows and the columns exchanged before the transform of 8 by 8 pixels.
var (
	inverseWhole = kernel.New(inverse8x8)
	inverseWide  = kernel.New(add8x4)
	inverseTall  = kernel.New(add4x8)
	inverseSmall = kernel.New(add4x4)
	writeSigned  = kernel.New(writeSignedPixels)
)

// newTransforms returns the transforms of the format.
func newTransforms() transforms {
	whole := inverseWhole.Best
	return transforms{
		whole: whole,
		add: [shapeCount]func(dst []byte, stride int, b []int16){
			shape8x8: func(dst []byte, stride int, b []int16) {
				block := (*blocks.Block)(b)
				whole(block)
				blocks.Add.Best(dst, stride, block)
			},
			shape8x4: inverseWide.Best, shape4x8: inverseTall.Best, shape4x4: inverseSmall.Best,
		},
		addMean: [shapeCount]func(dst []byte, stride int, b []int16){
			shape8x8: func(dst []byte, stride int, b []int16) {
				blocks.AddValue.Best(dst, stride, (3*((3*int32(b[0])+1)>>1)+16)>>5)
			},
			shape8x4: func(dst []byte, stride int, b []int16) {
				addSame(dst, stride, 8, 4, (17*((3*int32(b[0])+1)>>1)+64)>>7)
			},
			shape4x8: func(dst []byte, stride int, b []int16) {
				addSame(dst, stride, 4, 8, (12*((17*int32(b[0])+4)>>3)+64)>>7)
			},
			shape4x4: func(dst []byte, stride int, b []int16) {
				addSame(dst, stride, 4, 4, (17*((17*int32(b[0])+4)>>3)+64)>>7)
			},
		},
	}
}

// newOldTransforms returns the transforms of the older codecs. A stream of the main profile can use these.
func newOldTransforms() transforms {
	// part returns a function that copies the coefficients, because the function in blocks needs the memory of a complete block.
	part := func(add func(dst []byte, stride int, b *blocks.Block)) func(dst []byte, stride int, b []int16) {
		return func(dst []byte, stride int, b []int16) {
			var block blocks.Block
			copy(block[:], b)
			add(dst, stride, &block)
		}
	}
	add := [shapeCount]func(dst []byte, stride int, b []int16){
		shape8x8: func(dst []byte, stride int, b []int16) {
			block := (*blocks.Block)(b)
			blocks.Inverse.Best(block)
			blocks.Add.Best(dst, stride, block)
		},
		shape8x4: part(blocks.AddWide), shape4x8: part(blocks.AddTall), shape4x4: part(blocks.AddSmall),
	}
	return transforms{whole: blocks.Inverse.Best, add: add, addMean: add}
}

// addSame adds a number to pixels.
//
// Parameters:
//   - dst, stride: the pixels.
//   - width, height: the size of the block.
//   - value: the number.
func addSame(dst []byte, stride, width, height int, value int32) {
	for y := range height {
		row := dst[y*stride:][:width]
		for x, v := range row {
			row[x] = clipByte(int32(v) + value)
		}
	}
}

// clipByte limits a value to the range of a pixel.
//
// Parameters:
//   - v: the value.
func clipByte(v int32) byte { return byte(max(0, min(255, v))) }

// writeSignedPixels writes a block with the value zero in the middle of the range of pixels.
//
// Parameters:
//   - dst, stride: the pixels.
//   - b: the block.
func writeSignedPixels(dst []byte, stride int, b *blocks.Block) {
	for y := range 8 {
		out, in := dst[y*stride:][:8], b[y*8:][:8]
		for x, v := range in {
			out[x] = clipByte(int32(v) + 128)
		}
	}
}

// line8 has eight coefficients or pixels.
type line8 [8]int32

// inverse returns the inverse transform of eight coefficients, before the shift.
//
// Parameters:
//   - round: the number to add for the shift.
func (s *line8) inverse(round int32) line8 {
	t1, t2 := 12*(s[0]+s[4])+round, 12*(s[0]-s[4])+round
	t3, t4 := 16*s[2]+6*s[6], 6*s[2]-16*s[6]
	a, b, c, d := t1+t3, t2+t4, t2-t4, t1-t3
	e := 16*s[1] + 15*s[3] + 9*s[5] + 4*s[7]
	f := 15*s[1] - 4*s[3] - 16*s[5] - 9*s[7]
	g := 9*s[1] - 16*s[3] + 4*s[5] + 15*s[7]
	h := 4*s[1] - 9*s[3] + 15*s[5] - 16*s[7]
	return line8{a + e, b + f, c + g, d + h, d - h, c - g, b - f, a - e}
}

// inverse4 returns the inverse transform of four coefficients, before the shift.
//
// Parameters:
//   - s0, s1, s2, s3: the coefficients.
//   - round: the number to add for the shift.
func inverse4(s0, s1, s2, s3, round int32) (a, b, c, d int32) {
	t1, t2 := 17*(s0+s2)+round, 17*(s0-s2)+round
	t3, t4 := 22*s1+10*s3, 22*s3-10*s1
	return t1 + t3, t2 - t4, t2 + t4, t1 - t3
}

// These are the numbers for the shifts after the transforms. The second transform of eight values adds one more for the last four.
const (
	firstRound, firstShift   = 4, 3
	secondRound, secondShift = 64, 7
)

// inverse8x8 is the inverse transform of a block. The rows and columns of the coefficients are exchanged.
//
// Parameters:
//   - b: the block.
func inverse8x8(b *blocks.Block) {
	var middle blocks.Block
	for i := range 8 {
		in := line8{
			int32(b[i]), int32(b[i+8]), int32(b[i+16]), int32(b[i+24]), int32(b[i+32]), int32(b[i+40]), int32(b[i+48]), int32(b[i+56]),
		}
		for j, v := range in.inverse(firstRound) {
			middle[i*8+j] = int16(v >> firstShift)
		}
	}
	for i := range 8 {
		in := line8{
			int32(middle[i]), int32(middle[i+8]), int32(middle[i+16]), int32(middle[i+24]),
			int32(middle[i+32]), int32(middle[i+40]), int32(middle[i+48]), int32(middle[i+56]),
		}
		for j, v := range in.inverse(secondRound) {
			b[i+j*8] = int16((v + int32(j>>2)) >> secondShift)
		}
	}
}

// add8x4 adds the inverse transform of 8 columns and 4 rows to pixels.
//
// Parameters:
//   - dst, stride: the pixels.
//   - b: the coefficients.
func add8x4(dst []byte, stride int, b []int16) {
	var middle [32]int16
	for y := range 4 {
		row := b[y*8:][:8]
		in := line8{
			int32(row[0]), int32(row[1]), int32(row[2]), int32(row[3]), int32(row[4]), int32(row[5]), int32(row[6]), int32(row[7]),
		}
		for x, v := range in.inverse(firstRound) {
			middle[y*8+x] = int16(v >> firstShift)
		}
	}
	addColumns4(dst, stride, middle[:], 8)
}

// addColumns4 adds the inverse transform of columns with four values to pixels.
//
// Parameters:
//   - dst, stride: the pixels.
//   - b: the values after the transform of the rows. The distance between two rows is eight.
//   - width: the number of columns.
func addColumns4(dst []byte, stride int, b []int16, width int) {
	r0, r1, r2, r3 := dst[:width], dst[stride:][:width], dst[2*stride:][:width], dst[3*stride:][:width]
	for x := range width {
		v0, v1, v2, v3 := inverse4(int32(b[x]), int32(b[x+8]), int32(b[x+16]), int32(b[x+24]), secondRound)
		r0[x] = clipByte(int32(r0[x]) + v0>>secondShift)
		r1[x] = clipByte(int32(r1[x]) + v1>>secondShift)
		r2[x] = clipByte(int32(r2[x]) + v2>>secondShift)
		r3[x] = clipByte(int32(r3[x]) + v3>>secondShift)
	}
}

// inverseRows4 is the inverse transform of rows with four values.
//
// Parameters:
//   - dst: gets the values.
//   - b: the coefficients. The distance between two rows is eight in dst and b.
//   - height: the number of rows.
func inverseRows4(dst, b []int16, height int) {
	for y := range height {
		in, out := b[y*8:][:4], dst[y*8:][:4]
		v0, v1, v2, v3 := inverse4(int32(in[0]), int32(in[1]), int32(in[2]), int32(in[3]), firstRound)
		out[0], out[1], out[2], out[3] = int16(v0>>firstShift), int16(v1>>firstShift), int16(v2>>firstShift), int16(v3>>firstShift)
	}
}

// add4x8 adds the inverse transform of 4 columns and 8 rows to pixels.
//
// Parameters: refer to add8x4.
func add4x8(dst []byte, stride int, b []int16) {
	var middle blocks.Block
	inverseRows4(middle[:], b, 8)
	for x := range 4 {
		in := line8{
			int32(middle[x]), int32(middle[x+8]), int32(middle[x+16]), int32(middle[x+24]),
			int32(middle[x+32]), int32(middle[x+40]), int32(middle[x+48]), int32(middle[x+56]),
		}
		for y, v := range in.inverse(secondRound) {
			p := &dst[y*stride+x]
			*p = clipByte(int32(*p) + (v+int32(y>>2))>>secondShift)
		}
	}
}

// add4x4 adds the inverse transform of 4 columns and 4 rows to pixels.
//
// Parameters: refer to add8x4.
func add4x4(dst []byte, stride int, b []int16) {
	var middle [32]int16
	inverseRows4(middle[:], b, 4)
	addColumns4(dst, stride, middle[:], 4)
}
