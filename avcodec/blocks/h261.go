// Loop filter of H.261
// Copyright (c) 2002-2004 Michael Niedermayer <michaelni@gmx.at>
// Copyright (c) 2004 Maarten Daniels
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

// Ported to Go from libavcodec/h261.c in FFmpeg 9.1.

package blocks

// SmoothPrediction filters the rows and the columns of a block of 8 by 8 pixels. H.261 has this filter for the
// prediction. The pixels at the edges get only one of the two filters.
//
// Parameters:
//   - pixels, stride: the pixels of the block.
func SmoothPrediction(pixels []byte, stride int) {
	var sums [64]int
	for y := range 8 {
		row := pixels[y*stride:][:8]
		for x, v := range row {
			if sums[8*y+x] = 4 * int(v); y > 0 && y < 7 {
				sums[8*y+x] = int(pixels[(y-1)*stride+x]) + 2*int(v) + int(pixels[(y+1)*stride+x])
			}
		}
	}
	for y := range 8 {
		row, sum := pixels[y*stride:][:8], sums[8*y:][:8]
		row[0], row[7] = byte((sum[0]+2)>>2), byte((sum[7]+2)>>2)
		for x := 1; x < 7; x++ {
			row[x] = byte((sum[x-1] + 2*sum[x] + sum[x+1] + 8) >> 4)
		}
	}
}
