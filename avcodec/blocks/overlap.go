// Blocks from predictions that overlap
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

// Ported to Go from libavcodec/mpegvideo_motion.c in FFmpeg 9.1.

package blocks

// These are the indexes of the predictions that an [Overlap] mixes.
const (
	OverlapMiddle = iota // With the vector of the block.
	OverlapTop           // With the vector of the block above, and so on.
	OverlapLeft
	OverlapRight
	OverlapBottom
	OverlapCount
)

// overlapWeights has the weight of each prediction for each pixel. The sum of the weights of a pixel is 8.
var overlapWeights = [OverlapCount][64]uint16{
	OverlapMiddle: {
		4, 5, 5, 5, 5, 5, 5, 4, 5, 5, 5, 5, 5, 5, 5, 5, 5, 5, 6, 6, 6, 6, 5, 5, 5, 5, 6, 6, 6, 6, 5, 5,
		5, 5, 6, 6, 6, 6, 5, 5, 5, 5, 6, 6, 6, 6, 5, 5, 5, 5, 5, 5, 5, 5, 5, 5, 4, 5, 5, 5, 5, 5, 5, 4,
	},
	OverlapTop: {
		2, 2, 2, 2, 2, 2, 2, 2, 1, 1, 2, 2, 2, 2, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1,
	},
	OverlapLeft: {
		2, 1, 1, 1, 0, 0, 0, 0, 2, 2, 1, 1, 0, 0, 0, 0, 2, 2, 1, 1, 0, 0, 0, 0, 2, 2, 1, 1, 0, 0, 0, 0,
		2, 2, 1, 1, 0, 0, 0, 0, 2, 2, 1, 1, 0, 0, 0, 0, 2, 2, 1, 1, 0, 0, 0, 0, 2, 1, 1, 1, 0, 0, 0, 0,
	},
	OverlapRight: {
		0, 0, 0, 0, 1, 1, 1, 2, 0, 0, 0, 0, 1, 1, 2, 2, 0, 0, 0, 0, 1, 1, 2, 2, 0, 0, 0, 0, 1, 1, 2, 2,
		0, 0, 0, 0, 1, 1, 2, 2, 0, 0, 0, 0, 1, 1, 2, 2, 0, 0, 0, 0, 1, 1, 2, 2, 0, 0, 0, 0, 1, 1, 1, 2,
	},
	OverlapBottom: {
		32: 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 2, 2, 2, 2, 1, 1, 2, 2, 2, 2, 2, 2, 2, 2,
	},
}

// Overlap makes a block with 8x8 pixels from predictions with the vectors of the block and of the blocks around it, as in the
// advanced prediction mode of H.263. The zero value is ready to use.
type Overlap struct{ sums [64]uint16 }

// Add adds a prediction.
//
// Parameters:
//   - n: the index of the prediction, for example [OverlapMiddle]. The function [Overlap.Write] needs all of them.
//   - pixels: the prediction.
//   - stride: the distance between two rows.
func (o *Overlap) Add(n int, pixels []byte, stride int) {
	for y := range 8 {
		row, sum, weight := pixels[y*stride:][:8], o.sums[y*8:][:8], overlapWeights[n][y*8:][:8]
		for x, v := range row {
			sum[x] += uint16(v) * weight[x]
		}
	}
}

// Write writes the block.
//
// Parameters:
//   - dst: gets the pixels.
//   - stride: the distance between two rows in dst.
func (o *Overlap) Write(dst []byte, stride int) {
	for y := range 8 {
		row, sum := dst[y*stride:][:8], o.sums[y*8:][:8]
		for x := range row {
			row[x] = byte((sum[x] + 4) >> 3)
		}
	}
}
