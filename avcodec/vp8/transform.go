// Transforms of VP7 and VP8
// Copyright (C) 2010 David Conrad
// Copyright (C) 2010 Ronald S. Bultje
// Copyright (C) 2014 Peter Ross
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

// Ported to Go from libavcodec/vp8dsp.c in FFmpeg 9.1.

package vp8

import "github.com/avsuite-go/ffmpeg/internal/kernel"

// adder adds a transformed block of coefficients to pixels and clears the coefficients.
//
// Parameters:
//   - pix: the pixels, from the first one of the block.
//   - stride: the distance between two rows of pixels.
//   - block: the coefficients.
type adder func(pix []uint8, stride int, block *[16]int16)

// transforms has the functions for the coefficients of a format.
type transforms struct {
	// add adds a block to the pixels.
	add adder
	// addFirst is add for a block in which only the first coefficient is not zero.
	addFirst adder
	// spread transforms the block with the mean values. The results are the first coefficients of the luma blocks. If isFirst
	// is true, only the first value is not zero.
	spread func(r *residue, isFirst bool)
}

var (
	transforms7 = transforms{add7, addFirst7, spread7}
	transforms8 = transforms{addBlock8.Best, addFirst8, spread8}
)

// addBlock8 is the function add for VP8.
var addBlock8 = kernel.New[adder](add8)

// clip limits a number to the range of a pixel.
func clip(v int32) uint8 { return uint8(min(max(v, 0), 255)) }

// addValue adds a number to all pixels of a block.
//
// Parameters:
//   - pix, stride: refer to [adder].
//   - value: the number.
func addValue(pix []uint8, stride int, value int32) {
	for y := range 4 {
		row := (*[4]uint8)(pix[y*stride:])
		row[0], row[1] = clip(int32(row[0])+value), clip(int32(row[1])+value)
		row[2], row[3] = clip(int32(row[2])+value), clip(int32(row[3])+value)
	}
}

// addFirst8 is the function addFirst for VP8. Its parameters are those of [adder].
func addFirst8(pix []uint8, stride int, block *[16]int16) {
	addValue(pix, stride, (int32(block[0])+4)>>3)
	block[0] = 0
}

// rotate8 multiplies two numbers by a cosine and a sine.
//
// Parameters:
//   - a, b: the numbers.
func rotate8(a, b int32) (difference, sum int32) {
	cosine := func(v int32) int32 { return v*20091>>16 + v }
	sine := func(v int32) int32 { return v * 35468 >> 16 }
	return sine(a) - cosine(b), cosine(a) + sine(b)
}

// add8 is the function add for VP8. Its parameters are those of [adder].
func add8(pix []uint8, stride int, block *[16]int16) {
	var middle [16]int32
	for i := range 4 {
		a, b, c, d := int32(block[i]), int32(block[4+i]), int32(block[8+i]), int32(block[12+i])
		even, odd := a+c, a-c
		difference, sum := rotate8(b, d)
		row := (*[4]int32)(middle[4*i:])
		row[0], row[1] = int32(int16(even+sum)), int32(int16(odd+difference))
		row[2], row[3] = int32(int16(odd-difference)), int32(int16(even-sum))
	}
	*block = [16]int16{}
	for y := range 4 {
		even, odd := middle[y]+middle[8+y]+4, middle[y]-middle[8+y]+4
		difference, sum := rotate8(middle[4+y], middle[12+y])
		row := (*[4]uint8)(pix[y*stride:])
		row[0], row[1] = clip(int32(row[0])+(even+sum)>>3), clip(int32(row[1])+(odd+difference)>>3)
		row[2], row[3] = clip(int32(row[2])+(odd-difference)>>3), clip(int32(row[3])+(even-sum)>>3)
	}
}

// spread8 is the function spread for VP8.
//
// Parameters: refer to [transforms].
func spread8(r *residue, isFirst bool) {
	in := &r.means
	if isFirst {
		r.spreadValue((int32(in[0]) + 3) >> 3)
		return
	}
	var middle [16]int32
	for i := range 4 {
		a, b, c, d := int32(in[i]), int32(in[4+i]), int32(in[8+i]), int32(in[12+i])
		middle[i], middle[8+i] = int32(int16(a+d+b+c)), int32(int16(a+d-b-c))
		middle[4+i], middle[12+i] = int32(int16(a-d+b-c)), int32(int16(a-d-b+c))
	}
	for y := range 4 {
		a, b, c, d := middle[4*y]+3, middle[4*y+1], middle[4*y+2], middle[4*y+3]
		row := &r.blocks[y]
		row[0][0], row[2][0] = int16((a+d+b+c)>>3), int16((a+d-b-c)>>3)
		row[1][0], row[3][0] = int16((a-d+b-c)>>3), int16((a-d-b+c)>>3)
	}
	*in = [16]int16{}
}

// spreadValue sets the first coefficients of all luma blocks to a number, and clears the block with the mean values.
//
// Parameters:
//   - value: the number.
func (r *residue) spreadValue(value int32) {
	for y := range 4 {
		for x := range 4 {
			r.blocks[y][x][0] = int16(value)
		}
	}
	r.means[0] = 0
}

// transform7 transforms four numbers for VP7.
//
// Parameters:
//   - a, b, c, d: the numbers.
//   - round: the function adds this number before the shift.
//   - shift: the function divides by a power of two.
func transform7(a, b, c, d, round int32, shift uint) (int32, int32, int32, int32) {
	even, odd := (a+c)*23170+round, (a-c)*23170+round
	difference, sum := b*12540-d*30274, b*30274+d*12540
	return (even + sum) >> shift, (odd + difference) >> shift, (odd - difference) >> shift, (even - sum) >> shift
}

// transformRows7 transforms the rows of a block for VP7, and clears the block.
//
// Parameters:
//   - block: the coefficients.
func transformRows7(block *[16]int16) (out [16]int32) {
	for i := 0; i < 16; i += 4 {
		a, b, c, d := transform7(int32(block[i]), int32(block[i+1]), int32(block[i+2]), int32(block[i+3]), 0, 14)
		out[i], out[i+1], out[i+2], out[i+3] = int32(int16(a)), int32(int16(b)), int32(int16(c)), int32(int16(d))
	}
	*block = [16]int16{}
	return out
}

// add7 is the function add for VP7. Its parameters are those of [adder].
func add7(pix []uint8, stride int, block *[16]int16) {
	middle := transformRows7(block)
	pix = pix[:3*stride+4]
	for x := range 4 {
		a, b, c, d := transform7(middle[x], middle[4+x], middle[8+x], middle[12+x], 1<<17, 18)
		pix[x], pix[stride+x] = clip(int32(pix[x])+a), clip(int32(pix[stride+x])+b)
		pix[2*stride+x], pix[3*stride+x] = clip(int32(pix[2*stride+x])+c), clip(int32(pix[3*stride+x])+d)
	}
}

// mean7 transforms a block in which only the first coefficient is not zero.
//
// Parameters:
//   - v: the coefficient.
func mean7(v int16) int32 { return (23170*(23170*int32(v)>>14) + 1<<17) >> 18 }

// addFirst7 is the function addFirst for VP7. Its parameters are those of [adder].
func addFirst7(pix []uint8, stride int, block *[16]int16) {
	addValue(pix, stride, mean7(block[0]))
	block[0] = 0
}

// spread7 is the function spread for VP7.
//
// Parameters: refer to [transforms].
func spread7(r *residue, isFirst bool) {
	if isFirst {
		r.spreadValue(mean7(r.means[0]))
		return
	}
	middle := transformRows7(&r.means)
	for x := range 4 {
		a, b, c, d := transform7(middle[x], middle[4+x], middle[8+x], middle[12+x], 1<<17, 18)
		r.blocks[0][x][0], r.blocks[1][x][0], r.blocks[2][x][0], r.blocks[3][x][0] = int16(a), int16(b), int16(c), int16(d)
	}
}
