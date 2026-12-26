// Transforms of RealVideo 6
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

// Ported to Go from libavcodec/rv60dsp.c in FFmpeg 9.1.

package rv60

import (
	"math"

	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

// transform calculates the inverse transform of a row or a column. It replaces the coefficients by the result, without the rounding.
//
// Parameters:
//   - v: the coefficients.
//   - size: the number of coefficients, which is 4, 8 or 16.
func transform(v *[16]int32, size int) {
	switch size { // These are direct calls. Thus, the compiler can keep the coefficients on the stack.
	case 4:
		transform4(v)
	case 8:
		transform8(v)
	default:
		transform16(v)
	}
}

// transform4 is [transform] for 4 coefficients.
func transform4(v *[16]int32) {
	a, b, c, d := v[0], v[1], v[2], v[3]
	t0, t1 := 13*(a+c), 13*(a-c)
	t2, t3 := 7*b-17*d, 7*d+17*b
	v[0], v[1], v[2], v[3] = t0+t3, t1+t2, t1-t2, t0-t3
}

// transform8 is [transform] for 8 coefficients.
func transform8(v *[16]int32) {
	a, b, c, d, e, f, g, h := v[0], v[1], v[2], v[3], v[4], v[5], v[6], v[7]
	t0, t1 := 37*(a+e), 37*(a-e)
	t2, t3 := 48*c+20*g, 20*c-48*g
	even := [4]int32{t0 + t2, t1 + t3, t1 - t3, t0 - t2}
	odd := [4]int32{
		51*b + 43*d + 29*f + 10*h,
		43*b - 10*d - 51*f - 29*h,
		29*b - 51*d + 10*f + 43*h,
		10*b - 29*d + 43*f - 51*h,
	}
	for i := range even {
		v[i], v[7-i] = even[i]+odd[i], even[i]-odd[i]
	}
}

// transform16 is [transform] for 16 coefficients.
func transform16(v *[16]int32) {
	t0, t1 := 26*(v[0]+v[8]), 26*(v[0]-v[8])
	t2, t3 := 14*v[4]-34*v[12], 34*v[4]+14*v[12]
	c, g, k, o := v[2], v[6], v[10], v[14]
	u0 := 36*c + 31*g + 20*k + 7*o
	u1 := 31*c - 7*g - 36*k - 20*o
	u2 := 20*c - 36*g + 7*k + 31*o
	u3 := 7*c - 20*g + 31*k - 36*o
	even := [8]int32{t0 + t3 + u0, t1 + t2 + u1, t1 - t2 + u2, t0 - t3 + u3, t0 - t3 - u3, t1 - t2 - u2, t1 + t2 - u1, t0 + t3 - u0}
	b, d, f, h, j, l, n, p := v[1], v[3], v[5], v[7], v[9], v[11], v[13], v[15]
	odd := [8]int32{
		37*b + 35*d + 32*f + 28*h + 23*j + 17*l + 11*n + 4*p,
		35*b + 23*d + 4*f - 17*h - 32*j - 37*l - 28*n - 11*p,
		32*b + 4*d - 28*f - 35*h - 11*j + 23*l + 37*n + 17*p,
		28*b - 17*d - 35*f + 4*h + 37*j + 11*l - 32*n - 23*p,
		23*b - 32*d - 11*f + 37*h - 4*j - 35*l + 17*n + 28*p,
		17*b - 37*d + 23*f + 11*h - 35*j + 28*l + 4*n - 32*p,
		11*b - 28*d + 37*f - 32*h + 17*j + 4*l - 23*n + 35*p,
		4*b - 11*d + 17*f - 23*h + 28*j - 32*l + 35*n - 37*p,
	}
	for i := range even {
		v[i], v[15-i] = even[i]+odd[i], even[i]-odd[i]
	}
}

// addInverse adds the inverse transform of a square block to the pixels, and sets the coefficients to zero.
//
// Parameters:
//   - dst: the pixels.
//   - stride: the distance between two rows of dst.
//   - block: the coefficients, row after row.
//   - size: the number of rows, which is 4, 8 or 16.
func addInverse(dst []byte, stride int, block []int16, size int) {
	var columns [256]int32
	shift := 7
	if size == 4 {
		shift = 5
	}
	round := int32(1) << (shift - 1)
	block = block[:size*size]
	for x := range size {
		var v [16]int32
		present := int16(0)
		for y := range size {
			c := block[y*size+x]
			v[y] = int32(c)
			present |= c
		}
		if present == 0 {
			continue
		}
		transform(&v, size)
		for y := range size {
			result := (v[y] + round) >> shift
			if size == 16 {
				result = min(max(result, math.MinInt16), math.MaxInt16) // Only the largest transform has a limit here.
			}
			columns[y*size+x] = result
		}
	}
	clear(block)
	for y := range size {
		var v [16]int32
		copy(v[:size], columns[y*size:])
		transform(&v, size)
		for x, row := 0, dst[y*stride:][:size]; x < len(row); x++ {
			row[x] = pixels.ClipUint8(int(row[x]) + int((v[x]+round)>>shift))
		}
	}
}
