// The motion of MPEG-4 part 2
// Copyright (c) 2000, 2001 Fabrice Bellard
// Copyright (c) 2002-2010 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libavcodec/mpeg4videodec.c, libavcodec/mpegvideo_motion.c and libavcodec/mpeg4videodsp.c in FFmpeg 9.1.

package mpegdec

import (
	"github.com/avsuite-go/ffmpeg/avcodec/blocks"
	"github.com/avsuite-go/ffmpeg/avcodec/mpeg4video"
)

// move implements [format].
func (d *mpeg4) move(direction int, reference *shown, mode blocks.Mode) {
	vectors := &d.vectors[direction]
	switch {
	case d.isGlobal && d.parts == 0 && d.headers.Warp.Points == 1:
		d.moveAll(reference, mode)
	case d.isGlobal && d.parts == 0:
		d.warp(reference, mode)
	case !d.headers.QuarterSample:
		d.decoder.move(direction, reference, mode)
	case d.parts == kindFour:
		var sum point
		p := &reference.planes[0]
		for n, v := range vectors {
			at := point{16*d.x + 8*(n&1) + v.x>>2, 16*d.y + 8*(n>>1) + v.y>>2}
			at, part := d.limit(at, point{v.x & 3, v.y & 3}, 16)
			src, stride := p.Block(at.x, at.y, 9, 9, d.spare, p.Stride)
			d.moveQuarter(mode, d.pixels(0, 8*(n&1), 8*(n>>1)), src, stride, 8, part)
			sum = sum.add(point{v.x / 2, v.y / 2})
		}
		d.moveChroma(reference, mode, sum)
	case d.parts == kindField:
		for i := range 2 {
			d.moveQuarterField(&fieldMove{reference, mode, i, d.fields[direction][i]}, vectors[i])
		}
	default:
		v := vectors[0]
		p, part := &reference.planes[0], point{v.x & 3, v.y & 3}
		at := point{16*d.x + v.x>>2, 16*d.y + v.y>>2}
		src, stride := p.Block(at.x, at.y, 17, 17, d.spare, p.Stride)
		d.moveQuarter(mode, d.pixels(0, 0, 0), src, stride, 16, part)
		d.limitChroma(reference, d.isOutside(reference, at, part, 16))
		at, half := halfPosition(d.chromaVector(v))
		at = point{8*d.x + at.x, 8*d.y + at.y}
		d.moveBlock(reference, 1, mode, blocks.Size8, at, half, 8)
		d.moveBlock(reference, 2, mode, blocks.Size8, at, half, 8)
	}
}

// moveQuarter predicts a square of pixels with a vector for quarter pixels.
//
// Parameters:
//   - mode, dst, src, stride, width: refer to [blocks.QuarterFilter.Move].
//   - part: the quarters of a pixel.
func (d *mpeg4) moveQuarter(mode blocks.Mode, dst, src []byte, stride, width int, part point) {
	if d.errors.oldQuarters {
		d.quarters.MoveOld(mode, dst, src, stride, width, part.x|part.y<<2)
		return
	}
	d.quarters.Move(mode, dst, src, stride, width, part.x|part.y<<2)
}

// moveQuarterField predicts one field of a macroblock with a vector for quarter pixels.
//
// Parameters:
//   - m: the fields.
//   - v: the vector.
func (d *mpeg4) moveQuarterField(m *fieldMove, v point) {
	at, part := point{16*d.x + v.x>>2, 8*d.y + v.y>>2}, point{v.x & 3, v.y & 3}
	src, stride := m.block(d.spare, 0, at, 17, 9)
	dst := d.pixels(0, 0, m.target)
	d.moveQuarter(m.mode, dst, src, stride, 8, part)
	d.moveQuarter(m.mode, dst[8:], src[8:], stride, 8, part)

	isOutside := d.isOutside(m.reference, at, part, 8)
	chroma, half := halfPosition(point{v.x / 2, v.y >> 1})
	d.moveFieldChroma(m, point{8*d.x + chroma.x, 4*d.y + chroma.y}, half, isOutside)
}

// chromaVector returns the vector of the chroma for one of the luma. The unit is one quarter of a pixel in both.
//
// Parameters:
//   - v: the vector of the luma.
func (d *mpeg4) chromaVector(v point) point {
	switch {
	case d.errors.halvesChroma:
		rounds := [8]int{2: 1, 3: 1, 7: 1}
		return point{v.x>>1 + rounds[v.x&7], v.y>>1 + rounds[v.y&7]}
	case d.errors.roundsChroma:
		return point{v.x>>1 | v.x&1, v.y>>1 | v.y&1}
	}
	return point{v.x / 2, v.y / 2}
}

// halfPosition divides a vector for quarter pixels into full pixels and half pixels.
//
// Parameters:
//   - v: the vector. The quarters become halves.
func halfPosition(v point) (full point, half int) {
	x, y := v.x>>1|v.x&1, v.y>>1|v.y&1
	return point{x >> 1, y >> 1}, x&1 + y&1<<1
}

// moveAll predicts a macroblock if all pixels of the picture have the same motion.
//
// Parameters: refer to [decoder.moveBlock].
func (d *mpeg4) moveAll(reference *shown, mode blocks.Mode) {
	d.limitChroma(reference, true)
	accuracy := d.headers.Accuracy
	round := 128
	if mode == blocks.PutNoRound {
		round--
	}
	for i := range reference.planes {
		size, offset := 16, d.headers.Warp.Offset[min(i, 1)]
		if i > 0 {
			size = 8
		}
		at := point{size*d.x + offset[0]>>(accuracy+1), size*d.y + offset[1]>>(accuracy+1)}
		at, part := d.limit(at, point{offset[0] << (3 - accuracy), offset[1] << (3 - accuracy)}, size)
		if i == 0 && (part.x|part.y)&7 == 0 {
			d.moveBlock(reference, 0, mode, blocks.Size16, at, part.x>>3&1+part.y>>2&2, 16)
			continue
		}
		p := &reference.planes[i]
		src, stride := p.Block(at.x, at.y, size+1, size+1, d.spare, p.Stride)
		moveSixteenths(d.pixels(i, 0, 0), src, stride, size, part.x&15, part.y&15, round)
	}
}

// moveSixteenths predicts a square of pixels with a vector for one sixteenth of a pixel.
//
// Parameters:
//   - dst: gets the pixels.
//   - src: the pixels of the reference.
//   - stride: the distance between two rows in both.
//   - size: the width and the height.
//   - x, y: the parts of a pixel.
//   - round: the function adds this number before it removes 8 bits.
func moveSixteenths(dst, src []byte, stride, size, x, y, round int) {
	a, b, c, e := (16-x)*(16-y), x*(16-y), (16-x)*y, x*y
	for i := range size {
		row, upper, lower := dst[i*stride:][:size], src[i*stride:][:size+1], src[(i+1)*stride:][:size+1]
		for j := range row {
			row[j] = byte((a*int(upper[j]) + b*int(upper[j+1]) + c*int(lower[j]) + e*int(lower[j+1]) + round) >> 8)
		}
	}
}

// warp predicts a macroblock if each pixel of the picture has its own motion.
//
// Parameters: refer to [decoder.moveBlock].
func (d *mpeg4) warp(reference *shown, mode blocks.Mode) {
	w, shift := &d.headers.Warp, d.headers.Accuracy+1
	round := 1 << (2*shift - 1)
	if mode == blocks.PutNoRound {
		round--
	}
	for i := range reference.planes {
		p, size, offset := reference.planes[i], 16, w.Offset[min(i, 1)]
		if i > 0 {
			size = 8
			if d.hasRealEdges {
				p.Width, p.Height = (d.width+1)/2, (d.height+1)/2
			}
		}
		x, y := size*d.x, size*d.y
		// FFmpeg calculates with 32 bits.
		start := [2]int32{}
		for j := range start {
			start[j] = int32(offset[j] + w.Delta[j][0]*x + w.Delta[j][1]*y)
		}
		dst := d.pixels(i, 0, 0)
		for row := range size {
			at := [2]int32{start[0] + int32(w.Delta[0][1]*row), start[1] + int32(w.Delta[1][1]*row)}
			warpRow(dst[row*p.Stride:][:size], &p, at, [2]int32{int32(w.Delta[0][0]), int32(w.Delta[1][0])}, shift, round)
		}
	}
}

// warpRow predicts a row of pixels.
//
// Parameters:
//   - dst: gets the pixels.
//   - p: the pixels of the reference.
//   - at: the position of the first pixel in the reference. It has 16 fraction bits after those of shift.
//   - step: the distance to the position of the next pixel.
//   - shift: the number of fraction bits that the function uses.
//   - round: the function adds this number before it removes the fraction bits.
func warpRow(dst []byte, p *blocks.Plane, at, step [2]int32, shift, round int) {
	right, bottom, one := p.Width-1, p.Height-1, 1<<shift
	for i := range dst {
		x, y := int(at[0]>>16), int(at[1]>>16)
		partX, partY := x&(one-1), y&(one-1)
		x, y = x>>shift, y>>shift
		if x < 0 || x >= right {
			x, partX = min(max(x, 0), right), 0
		}
		if y < 0 || y >= bottom {
			y, partY = min(max(y, 0), bottom), 0
		}
		pixel := y*p.Stride + x
		nextX, nextY := pixel+min(partX, 1), min(partY, 1)*p.Stride
		upper := int(p.Pix[pixel])*(one-partX) + int(p.Pix[nextX])*partX
		lower := int(p.Pix[pixel+nextY])*(one-partX) + int(p.Pix[nextX+nextY])*partX
		dst[i] = byte((upper*(one-partY) + lower*partY + round) >> (2 * shift))
		at[0], at[1] = at[0]+step[0], at[1]+step[1]
	}
}

// averageVector returns the average motion of a macroblock that has the motion of the complete picture.
func (d *mpeg4) averageVector() point {
	return point{d.averagePart(0), d.averagePart(1)}
}

// averagePart returns one part of the average motion.
//
// Parameters:
//   - n: 0 for the horizontal part, and 1 for the vertical part.
func (d *mpeg4) averagePart(n int) int {
	h := &d.headers
	w, quarter := &h.Warp, 0
	if h.QuarterSample {
		quarter = 1
	}
	var v int
	if w.Points == 1 {
		if isOldDivX := h.DivX == (mpeg4video.Version{IsKnown: true, Number: 500, Build: 413}); isOldDivX && h.Accuracy >= quarter {
			v = w.Offset[0][n] / (1 << (h.Accuracy - quarter))
		} else {
			v = shiftRounded(w.Offset[0][n]<<quarter, h.Accuracy)
		}
	} else {
		// This is the difference between the position in the reference and that in the picture.
		dx, dy := int32(w.Delta[n][0]), int32(w.Delta[n][1])
		if one := int32(1) << (w.Shift + h.Accuracy + 1); n == 0 {
			dx -= one
		} else {
			dy -= one
		}
		start := int32(w.Offset[0][n]) + dx*int32(16*d.x) + dy*int32(16*d.y)
		var sum int32
		for y := range int32(16) {
			at := start + dy*y
			for range 16 {
				sum += at >> w.Shift
				at += dx
			}
		}
		v = shiftRounded(int(sum), h.Accuracy+8-quarter)
	}
	limit := 1 << (h.ForwardSize + 4)
	return min(max(v, -limit), limit-1)
}

// shiftRounded divides a number by a power of two and rounds the result to the nearest number. If two numbers are equally near, it
// takes the one that is farther from zero.
//
// Parameters:
//   - v: the number.
//   - shift: the number of bits.
func shiftRounded(v, shift int) int {
	half := 1 << shift >> 1
	if v > 0 {
		return (v + half) >> shift
	}
	return (v + half - 1) >> shift
}
