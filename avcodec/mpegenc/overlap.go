// Motion compensation with blocks that overlap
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

package mpegenc

import "github.com/avsuite-go/ffmpeg/avcodec/blocks"

// These are the indexes of the predictions that [slice.overlapBlock] mixes.
const (
	overlapMiddle = iota // With the vector of the block.
	overlapTop           // With the vector of the block above, and so on.
	overlapLeft
	overlapRight
	overlapBottom
	overlapCount
)

// overlapWeights has the weight of each prediction for each pixel. The sum of the weights of a pixel is 8.
var overlapWeights = [overlapCount][64]uint16{
	overlapMiddle: {
		4, 5, 5, 5, 5, 5, 5, 4, 5, 5, 5, 5, 5, 5, 5, 5, 5, 5, 6, 6, 6, 6, 5, 5, 5, 5, 6, 6, 6, 6, 5, 5,
		5, 5, 6, 6, 6, 6, 5, 5, 5, 5, 6, 6, 6, 6, 5, 5, 5, 5, 5, 5, 5, 5, 5, 5, 4, 5, 5, 5, 5, 5, 5, 4,
	},
	overlapTop: {
		2, 2, 2, 2, 2, 2, 2, 2, 1, 1, 2, 2, 2, 2, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1,
	},
	overlapLeft: {
		2, 1, 1, 1, 0, 0, 0, 0, 2, 2, 1, 1, 0, 0, 0, 0, 2, 2, 1, 1, 0, 0, 0, 0, 2, 2, 1, 1, 0, 0, 0, 0,
		2, 2, 1, 1, 0, 0, 0, 0, 2, 2, 1, 1, 0, 0, 0, 0, 2, 2, 1, 1, 0, 0, 0, 0, 2, 1, 1, 1, 0, 0, 0, 0,
	},
	overlapRight: {
		0, 0, 0, 0, 1, 1, 1, 2, 0, 0, 0, 0, 1, 1, 2, 2, 0, 0, 0, 0, 1, 1, 2, 2, 0, 0, 0, 0, 1, 1, 2, 2,
		0, 0, 0, 0, 1, 1, 2, 2, 0, 0, 0, 0, 1, 1, 2, 2, 0, 0, 0, 0, 1, 1, 2, 2, 0, 0, 0, 0, 1, 1, 1, 2,
	},
	overlapBottom: {
		32: 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 2, 2, 2, 2, 1, 1, 2, 2, 2, 2, 2, 2, 2, 2,
	},
}

// overlapBlocks predicts a macroblock with its vectors and the vectors of the blocks near it.
//
// Parameters:
//   - mode: refer to [blocks.Mode].
func (s *slice) overlapBlocks(mode blocks.Mode) {
	table, picture := s.current.vectors, s.current
	read := func(block, offset int) point { return table[s.blocks[block]+offset].point() }
	// near has the vectors of the four blocks in the middle, and the vectors around them. A macroblock at the edge of the picture
	// or near an intra macroblock uses its own vectors.
	var near [4][4]point
	for i := range 4 {
		x, y := i&1, i>>1
		own := read(i, 0)
		near[1+y][1+x] = own
		if y == 0 {
			if near[0][1+x] = own; s.mbY > 0 && !picture.isIntra[s.xy-s.mbStride] {
				near[0][1+x] = read(i, -s.blockStride)
			}
		} else {
			near[3][1+x] = own // The macroblock below does not have a vector in the bitstream at this time.
		}
		if x == 0 {
			if near[1+y][0] = own; s.mbX > 0 && !picture.isIntra[s.xy-1] {
				near[1+y][0] = read(i, -1)
			}
		} else if near[1+y][3] = own; s.mbX+1 < s.mbWidth && !picture.isIntra[s.xy+1] {
			near[1+y][3] = read(i, 1)
		}
	}
	sum := point{}
	for i := range 4 {
		x, y := 1+i&1, 1+i>>1
		s.overlapBlock(mode, i, [overlapCount]point{
			overlapMiddle: near[y][x], overlapTop: near[y-1][x], overlapLeft: near[y][x-1], overlapRight: near[y][x+1], overlapBottom: near[y+1][x],
		})
		sum = sum.add(near[y][x])
	}
	s.compensateChroma(&s.previous.planes, mode, sum)
}

// overlapBlock predicts one block with 8 rows of the luma.
//
// Parameters:
//   - mode: refer to [blocks.Mode].
//   - n: the number of the block.
//   - vectors: the vectors for each prediction.
func (s *slice) overlapBlock(mode blocks.Mode, n int, vectors [overlapCount]point) {
	var sums [64]uint16
	stride, scratch := s.stride, s.motion.scratch
	for i, v := range vectors {
		if i == 0 || v != vectors[overlapMiddle] {
			at, part := s.limitPosition(point{16*s.mbX + 8*(n&1), 16*s.mbY + 8*(n>>1)}.add(v.shift(1)), point{v.x & 1, v.y & 1}, 16)
			// The prediction in the middle stays in the first columns, because other vectors can be the same.
			target := scratch[8*min(i, 1):]
			blocks.HalfPels[mode][blocks.Size8][part.x+2*part.y].Best(target, s.fetch(&s.previous.planes[0], at.x, at.y, 9, 9), stride, 8)
			s.addWeighted(&sums, target, &overlapWeights[i])
			continue
		}
		s.addWeighted(&sums, scratch, &overlapWeights[i])
	}
	dst := s.output.pixels(0, 8*(n&1)+8*(n>>1)*stride)
	for y := range 8 {
		row := dst[y*stride:][:8]
		for x := range row {
			row[x] = byte((sums[y*8+x] + 4) >> 3)
		}
	}
}

// addWeighted adds the weighted pixels of a prediction.
//
// Parameters:
//   - sums: the sum for each pixel.
//   - pixels: the prediction.
//   - weights: the weight for each pixel.
func (s *slice) addWeighted(sums *[64]uint16, pixels []byte, weights *[64]uint16) {
	for y := range 8 {
		row, sum, weight := pixels[y*s.stride:][:8], sums[y*8:][:8], weights[y*8:][:8]
		for x, v := range row {
			sum[x] += uint16(v) * weight[x]
		}
	}
}
