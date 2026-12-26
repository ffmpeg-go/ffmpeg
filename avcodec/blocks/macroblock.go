// Prediction of a complete macroblock
// Copyright (c) 2000,2001 Fabrice Bellard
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

// MoveMacroblock copies a macroblock of a picture with 4:2:0 chroma, as H.263 does.
//
// Parameters:
//   - dst: the planes of the new picture.
//   - src: the planes of the other picture. All planes of dst and src with the same index have the same stride.
//   - x, y: the position of the macroblock in pixels.
//   - right, down: the motion vector in half pixels.
//   - mode: how to write the result.
//   - spare: memory for 17 rows of luma.
func MoveMacroblock(dst, src *[3]Plane, x, y, right, down int, mode Mode, spare []byte) {
	size, position := 16, down&1<<1|right&1
	fromX, fromY := x+right>>1, y+down>>1
	for i := range dst {
		if i == 1 {
			// The chroma has half of the vector. All parts of a pixel that are not zero give half a pixel.
			size, position = 8, (down&1|down>>1&1)<<1|right&1|right>>1&1
			x, y, fromX, fromY = x>>1, y>>1, fromX>>1, fromY>>1
		}
		stride := dst[i].Stride
		in, _ := src[i].Block(fromX, fromY, size+1, size+1, spare, stride)
		HalfPels[mode][min(i, 1)][position].Best(dst[i].Pix[y*stride+x:], in, stride, size)
	}
}
