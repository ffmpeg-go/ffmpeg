// Interpolation of blocks for the prediction of video
// Copyright (C) 2010 David Conrad
// Copyright (C) 2010 Ronald S. Bultje
// Copyright (C) 2014 Peter Ross
// Copyright (c) 2002-2012 Michael Niedermayer
// Copyright (C) 2012 Ronald S. Bultje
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

// Ported to Go from libavcodec/vp8dsp.c and libavcodec/videodsp_template.c in FFmpeg 9.1.

package blocks

import "github.com/avsuite-go/ffmpeg/internal/kernel"

// Plane is one plane of a picture that predicts blocks.
type Plane struct {
	Pix           []byte
	Stride        int
	Width, Height int // Outside of this size, the pixels at the edges continue.
}

// Block returns a block of the plane and its stride.
//
// Parameters:
//   - x, y: the position of the first pixel. It can be outside of the plane.
//   - width, height: the size of the block.
//   - spare: memory for the pixels, which the method uses if a part of the block is outside.
//   - stride: the distance between two rows in the spare memory.
func (p *Plane) Block(x, y, width, height int, spare []byte, stride int) ([]byte, int) {
	if x >= 0 && y >= 0 && x+width <= p.Width && y+height <= p.Height {
		return p.Pix[y*p.Stride+x:], p.Stride
	}
	if p.Width == 0 || p.Height == 0 {
		return spare, stride // There is no pixel to copy.
	}
	before := min(max(-x, 0), width)
	after := min(max(x+width-p.Width, 0), width)
	for i := range height {
		row := p.Pix[min(max(y+i, 0), p.Height-1)*p.Stride:][:p.Width]
		out := spare[i*stride:][:width]
		for j := range out[:before] {
			out[j] = row[0]
		}
		if before+after < width {
			copy(out[before:width-after], row[x+before:])
		}
		for j := width - after; j < width; j++ {
			out[j] = row[p.Width-1]
		}
	}
	return spare, stride
}

// Taps has the factors for six adjacent pixels, in units of 1/128. The sum is 128, and the sum of the negative factors
// is -32 or more. No factor can be more than 127.
type Taps [6]int8

// Interpolate calculates pixels between the pixels of a block.
//
// Parameters:
//   - dst: gets the block.
//   - src: the pixels, from the pixel that is two steps before the first one.
//   - dstStride, srcStride: the distances between two rows.
//   - step: the distance between the pixels that the filter combines: 1 for the horizontal direction, and srcStride for the
//     vertical direction.
//   - width, height: the size of the block. The width is 16, 8 or 4.
//   - f: the filter.
type Interpolate func(dst, src []byte, dstStride, srcStride, step, width, height int, f *Taps)

// Interpolator is the table of the versions of [Interpolate].
var Interpolator = kernel.New[Interpolate](interpolate)

// interpolate is the plain version of [Interpolate].
//
// Parameters: refer to Interpolate.
func interpolate(dst, src []byte, dstStride, srcStride, step, width, height int, f *Taps) {
	f0, f1, f2, f3, f4, f5 := int32(f[0]), int32(f[1]), int32(f[2]), int32(f[3]), int32(f[4]), int32(f[5])
	for y := range height {
		in, out := src[y*srcStride:][:5*step+width], dst[y*dstStride:][:width]
		a, b, c, d, e := in, in[step:], in[2*step:], in[3*step:], in[4*step:]
		in = in[5*step:]
		for x := range out {
			sum := int32(a[x])*f0 + int32(b[x])*f1 + int32(c[x])*f2 + int32(d[x])*f3 + int32(e[x])*f4 + int32(in[x])*f5
			out[x] = clipByte((sum + 64) >> 7)
		}
	}
}

// CopyBlock copies a block.
//
// Parameters:
//   - dst: gets the block.
//   - src: the pixels.
//   - dstStride, srcStride: the distances between two rows.
//   - width, height: the size of the block.
func CopyBlock(dst, src []byte, dstStride, srcStride, width, height int) {
	// A copy with a constant size does not need a call of a function.
	switch width {
	case 16:
		for y := range height {
			*(*[16]byte)(dst[y*dstStride:]) = [16]byte(src[y*srcStride:])
		}
	case 8:
		for y := range height {
			*(*[8]byte)(dst[y*dstStride:]) = [8]byte(src[y*srcStride:])
		}
	default:
		for y := range height {
			copy(dst[y*dstStride:][:width], src[y*srcStride:])
		}
	}
}
