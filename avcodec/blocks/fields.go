// Inverse transform for blocks with two fields
// Copyright (c) 2001 Michael Niedermayer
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

// Ported to Go from libavcodec/simple_idct.c in FFmpeg 9.1.

package blocks

// WriteFields transforms a block with separate coefficients for two fields, and writes the pixels. Each pair of rows has the sums of
// the fields and their differences. The block changes.
//
// Parameters:
//   - dst: the pixels.
//   - stride: the distance between two rows of the picture.
//   - b: the coefficients.
func WriteFields(dst []byte, stride int, b *Block) {
	for y := 0; y < 8; y += 2 {
		sums, differences := b[y*8:][:8], b[y*8+8:][:8]
		for x, a := range sums {
			sums[x], differences[x] = a+differences[x], a-differences[x]
		}
	}
	for y := range 8 {
		inverseRow(b[y*8:], w3, w4, 1<<10, 11)
	}
	const (
		factor1 = 2676 // cos(pi/8) / sqrt(2) * 4096
		factor2 = 1108 // sin(pi/8) / sqrt(2) * 4096
		half    = 1 << 11
		shift   = 17
		round   = 1 << (shift - 1)
	)
	for y := range 2 {
		for x := range 8 {
			at := func(i int) int32 { return int32(b[(2*i+y)*8+x]) }
			a0, a1, a2, a3 := at(0), at(1), at(2), at(3)
			outer, inner := (a0+a2)*half+round, (a0-a2)*half+round
			c1, c3 := a1*factor1+a3*factor2, a1*factor2-a3*factor1
			for i, v := range [4]int32{outer + c1, inner + c3, inner - c3, outer - c1} {
				dst[(2*i+y)*stride+x] = byte(min(max(v>>shift, 0), 255))
			}
		}
	}
}
