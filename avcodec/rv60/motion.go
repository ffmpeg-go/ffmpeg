// Motion compensation of RealVideo 6
// Copyright (c) 2007 Mike Melanson, Konstantin Shishkov
// Copyright (C) 2023 Peter Ross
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

// Ported to Go from libavcodec/rv60dec.c in FFmpeg 9.1.

package rv60

import (
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avcodec/blocks"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// vector is a motion vector. Its unit is a quarter of a pixel of the luma.
type vector struct{ x, y int16 }

// add returns the sum of two vectors.
//
// Parameters:
//   - w: the second vector.
func (v vector) add(w vector) vector { return vector{v.x + w.x, v.y + w.y} }

// source tells which references a block uses.
type source uint8

const (
	fromNothing source = iota // The block has no motion.
	fromLast
	fromNext     // The block of a P-picture uses the older of the two references. The vector is the forward one.
	fromBackward // The block of a B-picture uses the subsequent reference.
	fromBoth
)

// isLast tells if the forward vector is for the last reference.
func (s source) isLast() bool { return s == fromLast || s == fromBoth }

// has tells if the source has a vector.
//
// Parameters:
//   - direction: 0 for the forward vector, and 1 for the backward vector.
func (s source) has(direction int) bool {
	if direction == 0 {
		return s.isLast() || s == fromNext
	}
	return s == fromBackward || s == fromBoth
}

// matches tells if the vectors of two sources are for the same reference.
//
// Parameters:
//   - other: the second source.
//   - direction: refer to [source.has].
func (s source) matches(other source, direction int) bool {
	if direction == 0 {
		return s == other || s.isLast() && other.isLast()
	}
	return s.has(1) && other.has(1)
}

// motion is the motion of a block: the forward vector and the backward vector.
type motion struct {
	source  source
	vectors [2]vector
}

// isDifferent tells if the loop filter is necessary at the edge between two blocks.
//
// Parameters:
//   - other: the motion of the second block.
func (m *motion) isDifferent(other *motion) bool {
	if m.source != other.source {
		return true
	}
	sum := 0
	for i := range m.vectors {
		if m.source.has(i) {
			sum += absolute(int(m.vectors[i].x)-int(other.vectors[i].x)) + absolute(int(m.vectors[i].y)-int(other.vectors[i].y))
		}
	}
	return sum > 4
}

// absolute returns a number without its sign.
//
// Parameters:
//   - v: the number.
func absolute(v int) int { return max(v, -v) }

// middleStride is the distance between two rows in the result of the first of two filters.
const middleStride = 16

// readVector reads a vector.
func (r *row) readVector() vector {
	x, _ := r.r.SignedInterleaved()
	y, _ := r.r.SignedInterleaved()
	return vector{int16(x), int16(y)}
}

// readMotion reads the source and the vectors of a part of a unit.
//
// Parameters:
//   - size: the size of the unit in pixels.
//   - isWhole: the unit has only one part.
func (r *row) readMotion(size int, isWhole bool) (m motion) {
	switch {
	case r.d.picture != avutil.PictureB:
		m.source = fromLast
		if r.d.hasTwoReferences && r.r.Flag() {
			m.source = fromNext
		}
	case (size > smallest || isWhole) && !r.r.Flag():
		m.source = fromBoth
	case r.r.Flag():
		m.source = fromBackward
	default:
		m.source = fromLast
	}
	for i := range m.vectors {
		if m.source.has(i) {
			m.vectors[i] = r.readVector()
		}
	}
	return m
}

// predictVector returns the prediction of a vector from the parts to the left, above, and above to the right.
//
// Parameters:
//   - x, y: the position of the part in blocks.
//   - width: the number of columns of the part in blocks.
//   - source: the references of the part.
//   - direction: refer to [source.has].
func (d *decoder) predictVector(x, y, width int, source source, direction int) vector {
	var found [3]vector
	count, at := 0, y*d.blockStride+x
	examine := func(isAvailable bool, at int) {
		if !isAvailable {
			return
		}
		if m := &d.blocks[at].motion; m.source.matches(source, direction) {
			found[count] = m.vectors[direction]
			count++
		}
	}
	examine(x > 0, at-1)
	examine(y > 0, at-d.blockStride)
	examine(y > 0 && blockSize*(x+width+1) <= d.width, at-d.blockStride+width)
	switch count {
	case 0:
		return vector{}
	case 1:
		return found[0]
	case 2:
		return vector{int16((int(found[0].x) + int(found[1].x)) >> 1), int16((int(found[0].y) + int(found[1].y)) >> 1)}
	}
	return vector{blocks.Median(found[0].x, found[1].x, found[2].x), blocks.Median(found[0].y, found[1].y, found[2].y)}
}

// skipMotion returns the motion of a unit without vectors. It is that of an adjacent unit.
//
// Parameters:
//   - u: the unit.
//   - number: the number of the unit in the list of the neighbors with a different motion.
func (d *decoder) skipMotion(u *unit, number int) motion {
	size, at := u.size/blockSize, u.block
	hasLeft, hasTop := u.x > 0, u.y > 0
	var found [4]motion
	count := 0
	for _, neighbor := range [...]struct {
		isAvailable bool
		at          int
	}{
		{hasLeft, at - 1},
		{hasTop, at - d.blockStride},
		{hasTop && u.x+u.size < d.width, at - d.blockStride + size},
		{hasLeft && u.y+u.size < d.height, at + d.blockStride*size - 1},
		{hasLeft, at + d.blockStride*(size-1) - 1},
		{hasTop, at - d.blockStride + size - 1},
		{hasTop && hasLeft, at - d.blockStride - 1},
	} {
		if !neighbor.isAvailable || count == len(found) {
			continue
		}
		m := d.blocks[neighbor.at].motion
		if m.source == fromNothing || contains(found[:count], m) {
			continue
		}
		found[count] = m
		count++
	}
	if number >= count {
		return motion{source: fromLast}
	}
	return found[number]
}

// contains tells if a list has an item.
//
// Parameters:
//   - list: the list.
//   - item: the item.
func contains(list []motion, item motion) bool {
	for i := range list {
		if list[i] == item {
			return true
		}
	}
	return false
}

// tapsOf has the luma filters for one, two and three quarters of a pixel. The sum of the factors is 128.
var tapsOf = [4]blocks.Taps{1: {2, -10, 104, 40, -10, 2}, 2: {4, -20, 80, 80, -20, 4}, 3: {2, -10, 40, 104, -10, 2}}

// area is a rectangle of pixels.
type area struct{ x, y, width, height int }

// tiles calls a function for the parts of an area with a width of 16, 8 and 4 pixels.
//
// Parameters:
//   - width: the width of the area, which is a multiple of 4.
//   - f: gets the first column and the width of the part.
func tiles(width int, f func(x, width int)) {
	for x := 0; x < width; {
		part := 16
		for part > width-x {
			part /= 2
		}
		f(x, part)
		x += part
	}
}

// predictPart predicts an area from its references.
//
// Parameters:
//   - a: the area in the luma.
//   - m: the motion. The references exist.
func (r *row) predictPart(a area, m *motion) {
	d := r.d
	switch m.source {
	case fromLast:
		r.move(&d.current.planes, a, &d.last.planes, m.vectors[0], a.x, a.y)
	case fromNext:
		r.move(&d.current.planes, a, &d.next.planes, m.vectors[0], a.x, a.y)
	case fromBackward:
		r.move(&d.current.planes, a, &d.next.planes, m.vectors[1], a.x, a.y)
	case fromBoth:
		r.move(&d.current.planes, a, &d.last.planes, m.vectors[0], a.x, a.y)
		r.move(&r.second, a, &d.next.planes, m.vectors[1], 0, 0)
		for i := range d.current.planes {
			shift := min(i, 1)
			p, q := &d.current.planes[i], &r.second[i]
			for y := range a.height >> shift {
				average(p.Pix[(a.y>>shift+y)*p.Stride+a.x>>shift:][:a.width>>shift], q.Pix[y*q.Stride:])
			}
		}
	}
}

// average replaces pixels by the mean of two rows, without rounding.
//
// Parameters:
//   - dst: the first row.
//   - src: the second row.
func average(dst, src []byte) {
	src = src[:len(dst)]
	for x := range dst {
		dst[x] = byte((int(dst[x]) + int(src[x])) >> 1)
	}
}

// move copies an area from a reference with a motion vector.
//
// Parameters:
//   - dst: gets the pixels.
//   - a: the area in the picture.
//   - src: the reference.
//   - v: the vector.
//   - x, y: the position in dst.
func (r *row) move(dst *[3]blocks.Plane, a area, src *[3]blocks.Plane, v vector, x, y int) {
	out := dst[0].Pix[y*dst[0].Stride+x:]
	r.moveLuma(out, dst[0].Stride, area{a.x + int(v.x>>2), a.y + int(v.y>>2), a.width, a.height}, &src[0], int(v.x&3), int(v.y&3))
	horizontal, vertical := int(v.x)/2, int(v.y)/2
	part := area{a.x/2 + horizontal>>2, a.y/2 + vertical>>2, a.width / 2, a.height / 2}
	for i := 1; i < 3; i++ {
		p := &dst[i]
		r.moveChroma(p.Pix[y/2*p.Stride+x/2:], p.Stride, part, &src[i], horizontal&3, vertical&3)
	}
}

// moveLuma copies an area of the luma.
//
// Parameters:
//   - dst: gets the pixels.
//   - stride: the distance between two rows in dst and in the reference.
//   - a: the area in the reference.
//   - p: the plane of the reference.
//   - x, y: the part of a pixel in quarters.
func (r *row) moveLuma(dst []byte, stride int, a area, p *blocks.Plane, x, y int) {
	if x|y == 0 {
		src, _ := p.Block(a.x, a.y, a.width, a.height, r.spare, stride)
		blocks.CopyBlock(dst, src, stride, stride, a.width, a.height)
		return
	}
	// The filters read two pixels before the area and three pixels after it.
	src, _ := p.Block(a.x-2, a.y-2, a.width+5, a.height+5, r.spare, stride)
	switch {
	case y == 0:
		tiles(a.width, func(at, width int) {
			blocks.Interpolator.Best(dst[at:], src[2*stride+at:], stride, stride, 1, width, a.height, &tapsOf[x])
		})
	case x == 0:
		tiles(a.width, func(at, width int) {
			blocks.Interpolator.Best(dst[at:], src[2+at:], stride, stride, stride, width, a.height, &tapsOf[y])
		})
	case x == 3 && y == 3: // The mean of four pixels is sufficient here.
		for i := range a.height {
			above, below := src[(i+2)*stride+2:][:a.width+1], src[(i+3)*stride+2:][:a.width+1]
			row := dst[i*stride:][:a.width]
			for j := range row {
				row[j] = byte((int(above[j]) + int(above[j+1]) + int(below[j]) + int(below[j+1]) + 2) >> 2)
			}
		}
	default:
		tiles(a.width, func(at, width int) {
			blocks.Interpolator.Best(r.middle[:], src[at:], middleStride, stride, 1, width, a.height+5, &tapsOf[x])
			blocks.Interpolator.Best(dst[at:], r.middle[:], stride, middleStride, middleStride, width, a.height, &tapsOf[y])
		})
	}
}

// moveChroma copies an area of a chroma plane.
//
// Parameters: refer to [row.moveLuma].
func (r *row) moveChroma(dst []byte, stride int, a area, p *blocks.Plane, x, y int) {
	src, _ := p.Block(a.x, a.y, a.width+1, a.height+1, r.spare, stride)
	if x|y == 0 {
		blocks.CopyBlock(dst, src, stride, stride, a.width, a.height)
		return
	}
	if x == 3 && y == 3 {
		y = 2 // This is an error of the original decoder.
	}
	// The part is not always a square, but squares with one of these sizes can fill it.
	size := 1 << bits.TrailingZeros(uint(a.width|a.height|8))
	for row := 0; row < a.height; row += size {
		for column := 0; column < a.width; column += size {
			at := row*stride + column
			if size >= 4 {
				blocks.EighthPels[0][1-size>>3].Best(dst[at:], src[at:], stride, 2*x, 2*y, 32)
			} else {
				moveSmall(dst[at:], src[at:], stride, x, y)
			}
		}
	}
}

// moveSmall predicts 2x2 pixels of the chroma.
//
// Parameters:
//   - dst: gets the pixels.
//   - src: the pixels of the reference.
//   - stride: the distance between two rows in dst and src.
//   - x, y: the part of a pixel in quarters.
func moveSmall(dst, src []byte, stride, x, y int) {
	a, b, c, d := (4-x)*(4-y), x*(4-y), (4-x)*y, x*y
	for at := 0; at <= stride; at += stride {
		in, below, out := src[at:][:3], src[at+stride:][:3], dst[at:][:2]
		out[0] = byte((a*int(in[0]) + b*int(in[1]) + c*int(below[0]) + d*int(below[1]) + 8) >> 4)
		out[1] = byte((a*int(in[1]) + b*int(in[2]) + c*int(below[1]) + d*int(below[2]) + 8) >> 4)
	}
}
