// Motion of Sorenson Video 3
// Copyright (c) 2003 The FFmpeg Project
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

// Ported to Go from libavcodec/svq3.c and libavcodec/tpeldsp.c in FFmpeg 9.1.

package svq3

import (
	"github.com/avsuite-go/ffmpeg/avcodec/blocks"
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// vector is a motion vector. The unit is 1/6 of a pixel.
type vector struct{ x, y int16 }

// point is a motion vector or a position in a calculation.
type point struct{ x, y int }

// precision is the unit of the motion vectors of a macroblock in the stream.
type precision int

// These are the values of [precision].
const (
	fullPixels precision = iota
	halfPixels
	thirdPixels
	calculated // The vectors are not in the stream. The decoder calculates them from the subsequent reference.
)

// partSizes has the width and the height of the parts of a macroblock for each type of motion.
var partSizes = [7]point{{16, 16}, {8, 16}, {16, 8}, {8, 8}, {4, 8}, {8, 4}, {4, 4}}

// spareRows is the number of rows of the largest block with one more row.
const spareRows = macroblockSize + 1

// movePart predicts the pixels of a part of a macroblock.
//
// Parameters:
//   - p: the reference.
//   - at: the position of the part.
//   - size: its size.
//   - v: the motion vector in full pixels.
//   - position: the remaining part of the vector. For thirds of a pixel it is 4 times the vertical part plus the horizontal part, and
//     for halves it is an index for [blocks.HalfPels].
//   - isThird: tells if the remaining part has thirds of a pixel.
//   - mode: [blocks.Put] or [blocks.Average].
func (d *decoder) movePart(p *shown, at, size, v point, position int, isThird bool, mode blocks.Mode) {
	const margin = 16 // The largest distance of a block from the picture.
	from := point{
		min(max(at.x+v.x, -margin), 16*d.mbWidth-size.x+margin-1),
		min(max(at.y+v.y, -margin), 16*d.mbHeight-size.y+margin-1),
	}
	f := d.current.Frame
	for i := range f.Data[:3] {
		if i == 1 {
			// The vector of the chroma rounds to zero.
			if from.x < at.x {
				from.x++
			}
			if from.y < at.y {
				from.y++
			}
			from, at, size = point{from.x >> 1, from.y >> 1}, point{at.x >> 1, at.y >> 1}, point{size.x >> 1, size.y >> 1}
		}
		stride, plane := f.Linesize[i], d.plane(p, i)
		dst := f.Data[i][at.y*stride+at.x:]
		src, _ := plane.Block(from.x, from.y, size.x+1, size.y+1, d.spare, stride)
		switch {
		case isThird && position != 0:
			moveThird(dst, src, stride, size, &thirds[position], mode)
		case size.x >= 8:
			blocks.HalfPels[mode][2-size.x>>3][position].Best(dst, src, stride, size.y)
		default:
			blocks.SmallHalfPels[mode][2-size.x>>1][position](dst, src, stride, size.y)
		}
	}
}

// thirds has the weights of 4 pixels for each position between them, in units of 1/12. The pixels are the one before the position,
// the one to its right, the one below it, and the one below to the right.
var thirds = [11][4]uint32{
	1: {8, 4, 0, 0}, 2: {4, 8, 0, 0},
	4: {8, 0, 4, 0}, 5: {4, 3, 3, 2}, 6: {3, 4, 2, 3},
	8: {4, 0, 8, 0}, 9: {3, 2, 4, 3}, 10: {2, 3, 3, 4},
}

// moveThird copies a block that moves by thirds of a pixel.
//
// Parameters:
//   - dst: gets the block.
//   - src: the pixels.
//   - stride: the distance between two rows in dst and src.
//   - size: the size of the block.
//   - weights: refer to [thirds].
//   - mode: refer to [decoder.movePart].
func moveThird(dst, src []byte, stride int, size point, weights *[4]uint32, mode blocks.Mode) {
	// A multiplication replaces the division by 12. It is correct for all values. The positions in only one direction have a
	// different rounding, but the result is the same as in thirds.
	const factor, shift = 2731, 15
	round := uint32(6)
	if weights[1] == 0 || weights[2] == 0 {
		round = 4
	}
	for y := range size.y {
		row, a, b := dst[y*stride:][:size.x], src[y*stride:][:size.x+1], src[(y+1)*stride:][:size.x+1]
		for x := range row {
			v := (weights[0]*uint32(a[x]) + weights[1]*uint32(a[x+1]) + weights[2]*uint32(b[x]) + weights[3]*uint32(b[x+1]) + round) *
				factor >> shift
			if mode == blocks.Average {
				v = (v + uint32(row[x]) + 1) >> 1
			}
			row[x] = byte(v)
		}
	}
}

// errVector shows that a motion vector is not correct.
var errVector = picture.Invalid("motion vector")

// moveMacroblock reads the motion vectors of a macroblock for one direction and predicts the pixels.
//
// Parameters:
//   - kind: the type of the motion, which is an index for [partSizes].
//   - unit: the unit of the vectors.
//   - direction: 0 for the reference before the picture, and 1 for the one after it.
//   - mode: refer to [decoder.movePart].
func (d *decoder) moveMacroblock(kind int, unit precision, direction int, mode blocks.Mode) error {
	reference, size := d.last, partSizes[kind]
	if direction == 1 {
		reference = d.next
	}
	margin := 0
	if unit == calculated {
		margin = 16 * 6
	}
	for y := 0; y < 16; y += size.y {
		for x := 0; x < 16; x += size.x {
			at := point{16*d.x + x, 16*d.y + y}
			index := d.vectorIndex(x>>2, y>>2)
			var v, change point
			if unit == calculated {
				v = d.scaleVector(d.next.vectors[0][index], direction)
			} else {
				v = d.predictVector(x>>2, y>>2, size.x>>2, direction)
			}
			v.x = min(max(v.x, -margin-6*at.x), 6*(16*d.mbWidth-size.x-at.x)+margin)
			v.y = min(max(v.y, -margin-6*at.y), 6*(16*d.mbHeight-size.y-at.y)+margin)
			if unit != calculated {
				var isWide, isHigh bool
				change.y, isHigh = d.r.SignedInterleaved()
				change.x, isWide = d.r.SignedInterleaved()
				if !isWide || !isHigh || change.x != int(int16(change.x)) || change.y != int(int16(change.y)) {
					return errVector
				}
			}
			d.setVectors(direction, index, size, d.moveBy(reference, at, size, v, change, unit, mode))
		}
	}
	return nil
}

// moveBy predicts a part of a macroblock and returns its complete motion vector.
//
// Parameters:
//   - p, at, size, mode: refer to [decoder.movePart].
//   - v: the prediction of the vector.
//   - change: the difference from the prediction in the unit of the macroblock.
//   - unit: the unit.
func (d *decoder) moveBy(p *shown, at, size, v, change point, unit precision, mode blocks.Mode) vector {
	switch unit {
	case thirdPixels:
		v = point{(v.x+1)>>1 + change.x, (v.y+1)>>1 + change.y}
		full := point{floorDivide(v.x, 3), floorDivide(v.y, 3)}
		d.movePart(p, at, size, full, v.x-3*full.x+4*(v.y-3*full.y), true, mode)
		return vector{int16(2 * v.x), int16(2 * v.y)}
	case fullPixels:
		v = point{floorDivide(v.x+3, 6) + change.x, floorDivide(v.y+3, 6) + change.y}
		d.movePart(p, at, size, v, 0, false, mode)
		return vector{int16(6 * v.x), int16(6 * v.y)}
	default:
		v = point{floorDivide(v.x+1, 3) + change.x, floorDivide(v.y+1, 3) + change.y}
		d.movePart(p, at, size, point{v.x >> 1, v.y >> 1}, v.x&1+2*(v.y&1), false, mode)
		return vector{int16(3 * v.x), int16(3 * v.y)}
	}
}

// floorDivide returns the quotient, rounded down.
//
// Parameters:
//   - v: the number.
//   - by: the divisor, which is positive.
func floorDivide(v, by int) int {
	const large = 1 << 16 // This makes all numbers positive.
	return (v+by*large)/by - large
}

// scaleVector calculates a motion vector of a B-picture from the vector of the subsequent reference.
//
// Parameters:
//   - v: the vector of the reference.
//   - direction: refer to [decoder.moveMacroblock].
func (d *decoder) scaleVector(v vector, direction int) point {
	factor := d.position
	if direction == 1 {
		factor -= d.distance
	}
	scale := func(v int16) int { return (int(v)*2*factor/d.distance + 1) >> 1 }
	return point{scale(v.x), scale(v.y)}
}

// vectorIndex returns the index of a block in the list of the motion vectors.
//
// Parameters:
//   - x, y: the position of the block in the macroblock, in units of 4 pixels.
func (d *decoder) vectorIndex(x, y int) int { return 4*d.x + x + (4*d.y+y)*4*d.mbWidth }

// setVectors changes the motion vectors of a part of the macroblock.
//
// Parameters:
//   - direction: refer to [decoder.moveMacroblock].
//   - index: the index of the first block.
//   - size: the size of the part in pixels.
//   - v: the vector.
func (d *decoder) setVectors(direction, index int, size point, v vector) {
	for y := range size.y >> 2 {
		row := d.current.vectors[direction][index+y*4*d.mbWidth:][:size.x>>2]
		for x := range row {
			row[x] = v
		}
	}
}

// clearVectors sets the motion vectors of the macroblock in one direction to zero.
//
// Parameters:
//   - direction: refer to [decoder.moveMacroblock].
func (d *decoder) clearVectors(direction int) {
	d.setVectors(direction, d.vectorIndex(0, 0), point{16, 16}, vector{})
}

// predictVector returns the prediction of a motion vector from its neighbors.
//
// Parameters:
//   - x, y: the position of the part in the macroblock, in units of 4 pixels.
//   - width: the width of the part in the same unit.
//   - direction: refer to [decoder.moveMacroblock].
func (d *decoder) predictVector(x, y, width, direction int) point {
	list, index, stride := d.current.vectors[direction], d.vectorIndex(x, y), 4*d.mbWidth
	left := vector{}
	hasLeft := x > 0 || d.x > 0 && d.modes[d.y*d.mbWidth+d.x-1][modeRightTop] != unknownMode
	if hasLeft {
		left = list[index-1]
	}
	hasAbove, hasCorner := y > 0, y > 0 && x+width < 4
	if y == 0 && d.y > 0 {
		mb := (d.y-1)*d.mbWidth + d.x
		hasAbove = d.modes[mb][0] != unknownMode
		if hasCorner = hasAbove; x+width == 4 {
			hasCorner = hasAbove && d.x+1 < d.mbWidth && d.modes[mb+1][modeRightTop] != unknownMode
		}
	}

	// The corner is the block above to the right. If it is not available, the block above to the left replaces it.
	corner := vector{}
	switch {
	case hasCorner:
		corner = list[index-stride+width]
	case y > 0 && x == 0:
		hasCorner = true
		if hasLeft {
			corner = list[index-stride-1]
		}
	case x > 0:
		hasCorner = hasAbove
		if hasAbove {
			corner = list[index-stride-1]
		}
	case d.x > 0 && d.y > 0:
		// The median uses the vector in this position also if it is from a different slice.
		hasCorner = d.modes[(d.y-1)*d.mbWidth+d.x-1][modeRightBottom] != unknownMode
		corner = list[index-stride-1]
	}
	if !hasAbove && !hasCorner {
		return point{int(left.x), int(left.y)}
	}
	above := list[index-stride]
	return point{int(blocks.Median(left.x, above.x, corner.x)), int(blocks.Median(left.y, above.y, corner.y))}
}

// copyMacroblock predicts a macroblock that is not in the stream.
func (d *decoder) copyMacroblock() error {
	at, size := point{16 * d.x, 16 * d.y}, point{16, 16}
	kind := noMotion
	if d.picture == avutil.PictureB {
		kind = int(d.next.kinds[d.y*d.mbWidth+d.x])
	}
	if kind == noMotion {
		d.movePart(d.last, at, size, point{}, 0, false, blocks.Put)
		if d.picture == avutil.PictureB {
			d.movePart(d.next, at, size, point{}, 0, false, blocks.Average)
		}
		d.clearVectors(0)
		d.clearVectors(1)
		return nil
	}
	if err := d.moveMacroblock(kind, calculated, 0, blocks.Put); err != nil {
		return err
	}
	return d.moveMacroblock(kind, calculated, 1, blocks.Average)
}
