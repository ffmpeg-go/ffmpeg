// Prediction between pixels of VC-1
// Copyright (c) 2006-2007 Konstantin Shishkov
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

// Ported to Go from libavcodec/vc1dsp.c in FFmpeg 9.1.

package vc1

import (
	"github.com/avsuite-go/ffmpeg/avcodec/blocks"
	"github.com/avsuite-go/ffmpeg/internal/kernel"
)

// longMove copies a square block that moves by quarters of a pixel.
//
// Parameters:
//   - dst: gets the block.
//   - src: the pixels. It starts one row above and one column before the whole part of the position.
//   - stride: the distance between two rows in dst and src.
//   - x, y: the quarters of a pixel. They are not both zero.
//   - down: 1 if the prediction rounds down, and 0 if not.
type longMove func(dst, src []byte, stride, x, y, down int)

// chromaMove copies a square block that moves by eighths of a pixel. Each pixel is a weighted mean of four pixels.
//
// Parameters:
//   - dst: gets the block.
//   - src: the pixels.
//   - stride: the distance between two rows in dst and src.
//   - x, y: the eighths of a pixel.
//   - round: the number to add before the shift.
type chromaMove func(dst, src []byte, stride, x, y, round int)

// These functions predict blocks. The first index is 1 for the average with the pixels that are already there. The second index is
// 1 for the smaller size: 8 for luma, and 4 for chroma.
var (
	longMoves   [2][2]*kernel.Table[longMove]
	chromaMoves [2][2]*kernel.Table[chromaMove]
)

func init() {
	for average := range 2 {
		for i, size := range []int{16, 8} {
			longMoves[average][i] = kernel.New[longMove](func(dst, src []byte, stride, x, y, down int) {
				moveLong(dst, src, stride, size, x, y, down, average != 0)
			})
			chromaMoves[average][i] = kernel.New[chromaMove](func(dst, src []byte, stride, x, y, round int) {
				moveChroma(dst, src, stride, size/2, x, y, round, average != 0)
			})
		}
	}
}

// taps is a filter with four taps for a quarter of a pixel.
type taps struct {
	a, b, c, d int32
	shift      int // The sum of the taps is 1<<shift.
	part       int // The sum of this number for the two directions is twice the shift after the first of two filters.
}

// longTaps has the filter for each quarter of a pixel.
var longTaps = [4]taps{{}, {-4, 53, 18, -3, 6, 5}, {-1, 9, 9, -1, 4, 1}, {-3, 18, 53, -4, 6, 5}}

// moveLong is the plain version of the functions in longMoves.
//
// Parameters:
//   - dst, src, stride, x, y, down: refer to longMove.
//   - size: the number of columns and rows.
//   - average: true for the average with the pixels in dst.
func moveLong(dst, src []byte, stride, size, x, y, down int, average bool) {
	const extra = 3 // The filter for the rows reads this number of columns more than it writes.
	var middle [16 * (16 + extra)]int32
	across, along := &longTaps[x], &longTaps[y]
	// filter applies the first filter, or the only one. The distance between two of its pixels is step.
	filter := func(t *taps, src []byte, step, width, round, shift int) {
		for row := range size {
			in, out := src[row*stride:][:width+3*step], middle[row*(size+extra):][:width]
			for i := range out {
				sum := t.a*int32(in[i]) + t.b*int32(in[i+step]) + t.c*int32(in[i+2*step]) + t.d*int32(in[i+3*step])
				out[i] = (sum + int32(round)) >> uint(shift)
			}
		}
	}
	hasBoth := x != 0 && y != 0
	switch {
	case hasBoth:
		shift := (across.part + along.part) / 2
		filter(along, src, stride, size+extra, 1<<shift>>1-1+down, shift)
	case y != 0:
		filter(along, src[1:], stride, size, 1<<along.shift>>1-1+down, along.shift)
	default:
		filter(across, src[stride:], 1, size, 1<<across.shift>>1-down, across.shift)
	}
	for row := range size {
		in, out := middle[row*(size+extra):][:size+extra], dst[row*stride:][:size]
		for i := range out {
			value := in[i]
			if hasBoth {
				sum := across.a*in[i] + across.b*in[i+1] + across.c*in[i+2] + across.d*in[i+3]
				value = (sum + 64 - int32(down)) >> 7
			}
			pixel := clipByte(value)
			if average {
				pixel = byte((uint32(out[i]) + uint32(pixel) + 1) >> 1)
			}
			out[i] = pixel
		}
	}
}

// moveChroma is the plain version of the functions in chromaMoves.
//
// Parameters:
//   - dst, src, stride, x, y, round: refer to chromaMove.
//   - size: the number of columns and rows.
//   - average: true for the average with the pixels in dst.
func moveChroma(dst, src []byte, stride, size, x, y, round int, average bool) {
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

// moveHalf copies a block that moves by half pixels.
//
// Parameters:
//   - dst: gets the block.
//   - src: the pixels.
//   - stride: the distance between two rows in dst and src.
//   - size: blocks.Size16 or blocks.Size8.
//   - position: refer to [blocks.HalfPels].
//   - down: refer to longMove.
//   - average: true for the average with the pixels in dst.
func (d *decoder) moveHalf(dst, src []byte, stride, size, position, down int, average bool) {
	height := 16 >> size
	switch {
	case down == 0 && average:
		blocks.HalfPels[blocks.Average][size][position].Best(dst, src, stride, height)
	case down == 0:
		blocks.HalfPels[blocks.Put][size][position].Best(dst, src, stride, height)
	case !average:
		blocks.HalfPels[blocks.PutNoRound][size][position].Best(dst, src, stride, height)
	default:
		// The second average always rounds up.
		blocks.HalfPels[blocks.PutNoRound][size][position].Best(d.buffer, src, stride, height)
		blocks.HalfPels[blocks.Average][size][0].Best(dst, d.buffer, stride, height)
	}
}
