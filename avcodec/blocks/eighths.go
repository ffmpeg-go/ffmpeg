// Blocks that move by eighths of a pixel
// Copyright (c) 2006 Konstantin Shishkov
// Copyright (c) 2000, 2001 Fabrice Bellard
// Copyright (c) 2002-2004 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libavcodec/vc1dsp.c and libavcodec/h264chroma_template.c in FFmpeg 9.1.

package blocks

import "github.com/avsuite-go/ffmpeg/internal/kernel"

// EighthPel copies a square block that moves by eighths of a pixel. Each pixel is a weighted mean of four pixels.
//
// Parameters:
//   - dst: gets the block.
//   - src: the pixels.
//   - stride: the distance between two rows in dst and src.
//   - x, y: the eighths of a pixel.
//   - round: the number to add before the shift.
type EighthPel func(dst, src []byte, stride, x, y, round int)

// EighthPels has the functions of the type [EighthPel]. The first index is 1 for the average with the pixels that are already there.
// The second index is 0 for 8 columns and rows, and 1 for 4 columns and rows.
var EighthPels = func() (table [2][2]*kernel.Table[EighthPel]) {
	for average := range 2 {
		for i, size := range []int{8, 4} {
			table[average][i] = kernel.New[EighthPel](func(dst, src []byte, stride, x, y, round int) {
				moveEighths(dst, src, stride, size, x, y, round, average != 0)
			})
		}
	}
	return table
}()

// moveEighths is the plain version of the functions in [EighthPels].
//
// Parameters:
//   - dst, src, stride, x, y, round: refer to [EighthPel].
//   - size: the number of columns and rows.
//   - average: true for the average with the pixels in dst.
func moveEighths(dst, src []byte, stride, size, x, y, round int, average bool) {
	a, b, c, d := uint32((8-x)*(8-y)), uint32(x*(8-y)), uint32((8-x)*y), uint32(x*y)
	for row := range size {
		in, below := src[row*stride:][:size+1], src[(row+1)*stride:][:size+1]
		out := dst[row*stride:][:size]
		for i := range out {
			pixel := (a*uint32(in[i]) + b*uint32(in[i+1]) + c*uint32(below[i]) + d*uint32(below[i+1]) + uint32(round)) >> 6
			if average {
				pixel = (uint32(out[i]) + pixel + 1) >> 1
			}
			out[i] = byte(pixel)
		}
	}
}
