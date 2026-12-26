// Forward and inverse transforms
// Copyright (C) 1991-1996, Thomas G. Lane
// Copyright (c) 2001 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libavcodec/jfdctint_template.c, libavcodec/simple_idct_template.c, libavcodec/pixblockdsp.c and
// libavcodec/idctdsp.c in FFmpeg 9.1.

// Package blocks has the operations on blocks of pixels that many video codecs have in common: the transforms, and the
// movement of blocks by parts of a pixel.
package blocks

import (
	"encoding/binary"

	"github.com/avsuite-go/ffmpeg/internal/kernel"
)

// Block has the pixels or the coefficients of a square with eight rows.
type Block = [64]int16

// These are the functions on blocks that use most of the time.
var (
	Forward  = kernel.New(forwardDCT)
	Inverse  = kernel.New(inverseDCT)
	Read     = kernel.New(readPixels)
	Subtract = kernel.New(subtractPixels)
	Add      = kernel.New(addPixels)
	Write    = kernel.New(writePixels)
	AddValue = kernel.New(addValue)
	AddMean  = kernel.New(addMean) // Inverse and Add for a block that has only the first coefficient.

	ForwardDeep = kernel.New(forwardDCTDeep) // Forward for pixels with 9 or 10 bits.
	InverseDeep = kernel.New(inverseDCTDeep) // Inverse for pixels with 9 or 10 bits.
)

// readPixels copies pixels to a block.
//
// Parameters:
//   - b: gets the pixels.
//   - src: the pixels.
//   - stride: the distance between two rows in src.
func readPixels(b *Block, src []byte, stride int) {
	for y := range 8 {
		d, s := b[y*8:][:8], src[y*stride:][:8]
		for x := range d {
			d[x] = int16(s[x])
		}
	}
}

// subtractPixels calculates the difference between two squares of pixels.
//
// Parameters:
//   - d: gets the differences.
//   - a, b: the pixels.
//   - stride: the distance between two rows in a and b.
func subtractPixels(d *Block, a, b []byte, stride int) {
	for y := range 8 {
		row, p, q := d[y*8:][:8], a[y*stride:][:8], b[y*stride:][:8]
		for x := range row {
			row[x] = int16(p[x]) - int16(q[x])
		}
	}
}

// addPixels adds a block to pixels.
//
// Parameters:
//   - dst: the pixels.
//   - stride: the distance between two rows in dst.
//   - b: the block.
func addPixels(dst []byte, stride int, b *Block) {
	for y := range 8 {
		d, s := dst[y*stride:][:8], b[y*8:][:8]
		for x := range d {
			d[x] = clipByte(int32(d[x]) + int32(s[x]))
		}
	}
}

// writePixels writes a block to pixels. The parameters are the same as for [addPixels].
func writePixels(dst []byte, stride int, b *Block) {
	for y := range 8 {
		d, s := dst[y*stride:][:8], b[y*8:][:8]
		for x := range d {
			d[x] = clipByte(int32(s[x]))
		}
	}
}

// addMean adds the inverse transform of a block that has only the first coefficient to pixels.
//
// Parameters:
//   - dst, stride: refer to [addPixels].
//   - mean: the coefficient.
func addMean(dst []byte, stride int, mean int16) {
	addValue(dst, stride, inverseMean(mean))
}

// addValue adds a number to pixels.
//
// Parameters:
//   - dst, stride: refer to [addPixels].
//   - v: the number.
func addValue(dst []byte, stride int, v int32) {
	for y := range 8 {
		d := dst[y*stride:][:8]
		for x := range d {
			d[x] = clipByte(int32(d[x]) + v)
		}
	}
}

// WriteMean writes the inverse transform of a block that has only the first coefficient.
//
// Parameters:
//   - dst, stride: refer to [addPixels].
//   - mean: the coefficient.
func WriteMean(dst []byte, stride int, mean int16) { fill(dst, stride, clipByte(inverseMean(mean))) }

// fill writes the same value to all pixels of a block.
//
// Parameters:
//   - dst, stride: refer to [addPixels].
//   - v: the value.
func fill(dst []byte, stride int, v uint8) {
	row := uint64(v) * 0x0101010101010101
	for y := range 8 {
		binary.LittleEndian.PutUint64(dst[y*stride:], row)
	}
}

// inverseMean returns the pixel value of a block that has only the first coefficient.
//
// Parameters:
//   - mean: the coefficient.
func inverseMean(mean int16) int32 { return int32(int16((int32(mean<<3)*w4 + (1<<19)/w4*w4) >> 20)) }

// These are the constants of the forward transform. The names contain the value, and the scale is 1<<13.
const (
	fix0298 = 2446
	fix0390 = 3196
	fix0541 = 4433
	fix0765 = 6270
	fix0899 = 7373
	fix1175 = 9633
	fix1501 = 12299
	fix1847 = 15137
	fix1961 = 16069
	fix2053 = 16819
	fix2562 = 20995
	fix3072 = 25172
)

// forwardDCT transforms the pixels in a block to coefficients. The coefficients are eight times as large as in the usual
// definition of the transform.
//
// Parameters:
//   - b: the block.
func forwardDCT(b *Block) {
	for y := range 8 {
		forwardLine(b[y*8:][:8], 1, -4, 13-4) // Keep four more bits for the columns.
	}
	for x := range 8 {
		forwardLine(b[x:], 8, 4, 13+4)
	}
}

// forwardDCTDeep is [forwardDCT] for pixels with 9 or 10 bits. The coefficients are four times as large as in the usual
// definition of the transform.
//
// Parameters:
//   - b: the block.
func forwardDCTDeep(b *Block) {
	for y := range 8 {
		forwardLine(b[y*8:][:8], 1, -1, 13-1)
	}
	for x := range 8 {
		forwardLine(b[x:], 8, 2, 13+2)
	}
}

// forwardLine transforms one row or column. It is the method of C. Loeffler, A. Ligtenberg and G. Moschytz.
//
// Parameters:
//   - v: the values.
//   - step: the distance between two values.
//   - shift: the number of bits to remove from the results that have no product. If it is negative, it adds bits.
//   - productShift: the number of bits to remove from the results with products.
func forwardLine(v []int16, step, shift, productShift int) {
	_ = v[7*step]
	at := func(i int) int32 { return int32(v[i*step]) }
	s0, s1, s2, s3 := at(0)+at(7), at(1)+at(6), at(2)+at(5), at(3)+at(4)
	d0, d1, d2, d3 := at(0)-at(7), at(1)-at(6), at(2)-at(5), at(3)-at(4)

	// The even part.
	a, b, c, d := s0+s3, s1+s2, s1-s2, s0-s3
	if shift < 0 {
		v[0], v[4*step] = int16((a+b)<<uint(-shift)), int16((a-b)<<uint(-shift))
	} else {
		round := int32(1) << uint(shift-1)
		v[0], v[4*step] = int16((a+b+round)>>uint(shift)), int16((a-b+round)>>uint(shift))
	}
	round := int32(1) << uint(productShift-1)
	z := (c + d) * fix0541
	v[2*step] = int16((z + d*fix0765 + round) >> uint(productShift))
	v[6*step] = int16((z - c*fix1847 + round) >> uint(productShift))

	// The odd part.
	z1, z2, z3, z4 := d3+d0, d2+d1, d3+d1, d2+d0
	z5 := (z3 + z4) * fix1175
	z1, z2 = -z1*fix0899, -z2*fix2562
	z3, z4 = z5-z3*fix1961, z5-z4*fix0390
	v[7*step] = int16((d3*fix0298 + z1 + z3 + round) >> uint(productShift))
	v[5*step] = int16((d2*fix2053 + z2 + z4 + round) >> uint(productShift))
	v[3*step] = int16((d1*fix3072 + z2 + z3 + round) >> uint(productShift))
	v[step] = int16((d0*fix1501 + z1 + z4 + round) >> uint(productShift))
}

// These are the constants of the inverse transform: the cosine of i*pi/16, multiplied by the square root of two and by 1<<14.
const (
	w1 = 22725
	w2 = 21407
	w3 = 19266
	w4 = 16383
	w5 = 12873
	w6 = 8867
	w7 = 4520

	// The transform for 9 and 10 bits uses these values.
	w3Deep = 19265
	w4Deep = 16384
)

// inverseDCT transforms the coefficients in a block to pixels.
//
// Parameters:
//   - b: the block.
func inverseDCT(b *Block) {
	for y := range 8 {
		inverseRow(b[y*8:], w3, w4, 1<<10, 11)
	}
	for x := range 8 {
		inverseLine(b[x:], 8, w3, w4, (1<<19)/w4*w4, 20)
	}
}

// inverseDCTDeep is [inverseDCT] for pixels with 9 or 10 bits.
//
// Parameters:
//   - b: the block.
func inverseDCTDeep(b *Block) {
	for y := range 8 {
		inverseRow(b[y*8:], w3Deep, w4Deep, 1<<11, 12)
	}
	for x := range 8 {
		inverseLine(b[x:], 8, w3Deep, w4Deep, 1<<18, 19)
	}
}

// inverseRow transforms a row.
//
// Parameters:
//   - b: the row.
//   - w3, w4, round, shift: refer to [inverseLine].
func inverseRow(b []int16, w3, w4, round int32, shift uint) {
	row := (*[8]int16)(b)
	if row[1]|row[2]|row[3]|row[4]|row[5]|row[6]|row[7] == 0 {
		v := row[0] << (14 - shift) // The result is not the same as with the constants.
		*row = [8]int16{v, v, v, v, v, v, v, v}
		return
	}
	inverseLine(row[:], 1, w3, w4, round, shift)
}

// inverseLine transforms one row or column.
//
// Parameters:
//   - v: the values.
//   - step: the distance between two values.
//   - w3, w4: the constants that depend on the number of bits.
//   - round: the value to add before the shift.
//   - shift: the number of bits to remove.
func inverseLine(v []int16, step int, w3, w4, round int32, shift uint) {
	_ = v[7*step]
	at := func(i int) int32 { return int32(v[i*step]) }
	even0, even4, even2, even6 := at(0)*w4+round, at(4)*w4, at(2), at(6)
	a0 := even0 + even4 + even2*w2 + even6*w6
	a1 := even0 - even4 + even2*w6 - even6*w2
	a2 := even0 - even4 - even2*w6 + even6*w2
	a3 := even0 + even4 - even2*w2 - even6*w6
	o1, o3, o5, o7 := at(1), at(3), at(5), at(7)
	b0 := o1*w1 + o3*w3 + o5*w5 + o7*w7
	b1 := o1*w3 - o3*w7 - o5*w1 - o7*w5
	b2 := o1*w5 - o3*w1 + o5*w7 + o7*w3
	b3 := o1*w7 - o3*w5 + o5*w3 - o7*w1
	v[0], v[7*step] = int16((a0+b0)>>shift), int16((a0-b0)>>shift)
	v[step], v[6*step] = int16((a1+b1)>>shift), int16((a1-b1)>>shift)
	v[2*step], v[5*step] = int16((a2+b2)>>shift), int16((a2-b2)>>shift)
	v[3*step], v[4*step] = int16((a3+b3)>>shift), int16((a3-b3)>>shift)
}

// Zigzag has the position of each coefficient in the sequence that most codecs use. The first step is to the right.
var Zigzag = [64]uint8{
	0, 1, 8, 16, 9, 2, 3, 10, 17, 24, 32, 25, 18, 11, 4, 5, 12, 19, 26, 33, 40, 48, 41, 34, 27, 20, 13, 6, 7, 14, 21, 28,
	35, 42, 49, 56, 57, 50, 43, 36, 29, 22, 15, 23, 30, 37, 44, 51, 58, 59, 52, 45, 38, 31, 39, 46, 53, 60, 61, 54, 47, 55, 62, 63,
}
