// Inverse transforms for H.264
// Copyright (c) 2004-2011 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libavcodec/h264idct_template.c and h264addpx_template.c in FFmpeg 9.1.

package h264

import (
	"unsafe"

	"github.com/avsuite-go/ffmpeg/avcodec/intra"
)

// All transforms use coefficients in the order of the columns. The functions with "add" in their names add the result to a
// prediction, with a limit, and then set the coefficients to zero.

// wrap keeps the lower 16 bits of a coefficient if the samples have 8 bits. Only damaged streams have larger coefficients,
// and the vector code uses only these bits.
//
// Parameters:
//   - v: the coefficient.
func wrap[P intra.Sample](v int32) int32 {
	if unsafe.Sizeof(P(0)) == 1 {
		return int32(int16(v))
	}
	return v
}

// addTransform4x4 applies the inverse transform to a 4x4 block.
//
// Parameters:
//   - pix: the plane, from the first sample of the block.
//   - stride: the distance between two rows.
//   - block: the coefficients.
//   - most: the largest value of a sample.
func addTransform4x4[P intra.Sample](pix []P, stride int, block *[16]int32, most int32) {
	block[0] = wrap[P](block[0] + 32) // This rounds all results.
	for i := range 4 {
		z0, z1 := block[i]+block[i+8], block[i]-block[i+8]
		z2, z3 := block[i+4]>>1-block[i+12], block[i+4]+block[i+12]>>1
		block[i], block[i+4] = wrap[P](z0+z3), wrap[P](z1+z2)
		block[i+8], block[i+12] = wrap[P](z1-z2), wrap[P](z0-z3)
	}
	r0, r1, r2, r3 := pix[:4], pix[stride:stride+4], pix[2*stride:2*stride+4], pix[3*stride:3*stride+4]
	for i := range 4 {
		b := block[4*i : 4*i+4]
		z0, z1 := b[0]+b[2], b[0]-b[2]
		z2, z3 := b[1]>>1-b[3], b[1]+b[3]>>1
		r0[i] = P(intra.Clip(int32(r0[i])+wrap[P](z0+z3)>>6, most))
		r1[i] = P(intra.Clip(int32(r1[i])+wrap[P](z1+z2)>>6, most))
		r2[i] = P(intra.Clip(int32(r2[i])+wrap[P](z1-z2)>>6, most))
		r3[i] = P(intra.Clip(int32(r3[i])+wrap[P](z0-z3)>>6, most))
	}
	*block = [16]int32{}
}

// transform8 applies the inverse transform to eight values.
//
// Parameters:
//   - v: the values. The function replaces them.
func transform8[P intra.Sample](v *[8]int32) {
	a0, a2 := v[0]+v[4], v[0]-v[4]
	a4, a6 := v[2]>>1-v[6], v[6]>>1+v[2]
	b0, b2, b4, b6 := a0+a6, a2+a4, a2-a4, a0-a6

	a1 := wrap[P](v[5] - v[3] - v[7] - v[7]>>1)
	a3 := wrap[P](v[1] + v[7] - v[3] - v[3]>>1)
	a5 := wrap[P](v[7] - v[1] + v[5] + v[5]>>1)
	a7 := wrap[P](v[3] + v[5] + v[1] + v[1]>>1)
	b1, b3, b5, b7 := a7>>2+a1, a3+a5>>2, a3>>2-a5, a7-a1>>2

	v[0], v[7] = b0+b7, b0-b7
	v[1], v[6] = b2+b5, b2-b5
	v[2], v[5] = b4+b3, b4-b3
	v[3], v[4] = b6+b1, b6-b1
}

// addTransform8x8 applies the inverse transform to an 8x8 block.
//
// Parameters: refer to [addTransform4x4].
func addTransform8x8[P intra.Sample](pix []P, stride int, block *[64]int32, most int32) {
	block[0] = wrap[P](block[0] + 32)
	var v [8]int32
	for i := range 8 {
		for j := range v {
			v[j] = block[8*j+i]
		}
		transform8[P](&v)
		for j := range v {
			block[8*j+i] = wrap[P](v[j])
		}
	}
	for i := range 8 {
		copy(v[:], block[8*i:8*i+8])
		transform8[P](&v)
		at := i
		for j := range v {
			pix[at] = P(intra.Clip(int32(pix[at])+wrap[P](v[j])>>6, most))
			at += stride
		}
	}
	*block = [64]int32{}
}

// addMean adds the first coefficient to all samples of a block. It is for a block without other coefficients.
//
// Parameters:
//   - pix, stride, most: refer to [addTransform4x4].
//   - n: the size of the block: 4 or 8.
//   - first: the coefficient. The function sets it to zero.
func addMean[P intra.Sample](pix []P, stride, n int, first *int32, most int32) {
	mean := (*first + 32) >> 6
	*first = 0
	for range n - 1 {
		row := pix[:n]
		for x := range row {
			row[x] = P(intra.Clip(int32(row[x])+mean, most))
		}
		pix = pix[stride:]
	}
	row := pix[:n]
	for x := range row {
		row[x] = P(intra.Clip(int32(row[x])+mean, most))
	}
}

// addDifferences adds a block without a transform. It is for blocks without loss.
//
// Parameters:
//   - pix, stride: refer to [addTransform4x4].
//   - n: the size of the block: 4 or 8.
//   - block: the differences. The function sets them to zero.
func addDifferences[P intra.Sample](pix []P, stride, n int, block []int32) {
	block = block[:n*n]
	for y := range n {
		row := pix[y*stride : y*stride+n]
		for x := range row {
			row[x] += P(block[y*n+x])
		}
	}
	clear(block)
}

// spreadLumaMeans applies the inverse transform and the scale to the first coefficients of the 16 blocks in a
// macroblock.
//
// Parameters:
//   - blocks: the coefficients of the macroblock. The function writes the first one of each block.
//   - means: the values from the stream.
//   - scale: the scale.
func spreadLumaMeans[P intra.Sample](blocks *[256]int32, means *[16]int32, scale int32) {
	var half [16]int32
	for i := range 4 {
		m := means[4*i : 4*i+4]
		z0, z1, z2, z3 := m[0]+m[1], m[0]-m[1], m[2]-m[3], m[2]+m[3]
		half[4*i], half[4*i+1], half[4*i+2], half[4*i+3] = z0+z3, z0-z3, z1-z2, z1+z2
	}
	for i, at := range [4]int{0, 2 * 16, 8 * 16, 10 * 16} {
		z0, z1 := half[i]+half[8+i], half[i]-half[8+i]
		z2, z3 := half[4+i]-half[12+i], half[4+i]+half[12+i]
		blocks[at] = wrap[P](((z0+z3)*scale + 128) >> 8)
		blocks[at+16] = wrap[P](((z1+z2)*scale + 128) >> 8)
		blocks[at+4*16] = wrap[P](((z1-z2)*scale + 128) >> 8)
		blocks[at+5*16] = wrap[P](((z0-z3)*scale + 128) >> 8)
	}
}

// spreadChromaMeans applies the inverse transform and the scale to the first coefficients of the 4 blocks in a chroma
// plane.
//
// Parameters:
//   - blocks: the coefficients of the plane. Each block has 16.
//   - scale: the scale.
func spreadChromaMeans[P intra.Sample](blocks *[256]int32, scale int32) {
	a, b, c, d := blocks[0], blocks[16], blocks[32], blocks[48]
	a, b, c, d = a+b, a-b, c+d, c-d
	blocks[0] = wrap[P]((a + c) * scale >> 7)
	blocks[16] = wrap[P]((b + d) * scale >> 7)
	blocks[32] = wrap[P]((a - c) * scale >> 7)
	blocks[48] = wrap[P]((b - d) * scale >> 7)
}

// spreadTallChromaMeans is [spreadChromaMeans] for 4:2:2, which has 8 blocks in a plane.
func spreadTallChromaMeans[P intra.Sample](blocks *[256]int32, scale int32) {
	var half [8]int32
	for i := range 4 {
		a, b := blocks[32*i], blocks[32*i+16]
		half[2*i], half[2*i+1] = a+b, a-b
	}
	for i := range 2 {
		z0, z1 := half[i]+half[4+i], half[i]-half[4+i]
		z2, z3 := half[2+i]-half[6+i], half[2+i]+half[6+i]
		at := 16 * i
		blocks[at] = wrap[P](((z0+z3)*scale + 128) >> 8)
		blocks[at+32] = wrap[P](((z1+z2)*scale + 128) >> 8)
		blocks[at+64] = wrap[P](((z1-z2)*scale + 128) >> 8)
		blocks[at+96] = wrap[P](((z0-z3)*scale + 128) >> 8)
	}
}
