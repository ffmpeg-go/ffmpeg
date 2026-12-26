// Loop filter of RealVideo 6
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

// Ported to Go from libavcodec/rv60dec.c and libavcodec/rv60data.h in FFmpeg 9.1.

package rv60

import "github.com/avsuite-go/ffmpeg/internal/pixels"

// strength tells how much the loop filter changes the pixels at one side of an edge. The two lowest bits are 0 for no change, 1 for
// a block with coefficients or a different motion, and 2 for a block without motion. The other bits are the quantizer.
type strength uint8

// makeStrength returns the strength for a block.
//
// Parameters:
//   - quantizer: the quantizer.
//   - level: the value of the lowest bits.
func makeStrength(quantizer, level int) strength { return strength(quantizer<<2 | level) }

// level returns the value of the two lowest bits.
func (s strength) level() int { return int(s & 3) }

// limits returns the properties of the filter for the quantizer.
func (s strength) limits() *[4]uint8 { return &filterLimits[s>>2] }

// most returns the largest change of a pixel at this side.
func (s strength) most() int {
	if s.level() == 0 {
		return 0
	}
	return int(s.limits()[s.level()-1])
}

// filterLimits has the properties of the loop filter for each quantizer: the largest change of a pixel for the levels 1 and 2, the
// factor for the difference at the edge, and the limit for the difference between the pixels of one side.
var filterLimits = [32][4]uint8{
	{0, 0, 128, 0}, {0, 0, 128, 0}, {0, 0, 128, 0}, {0, 0, 128, 0},
	{0, 0, 128, 0}, {0, 0, 128, 0}, {0, 0, 128, 0}, {0, 0, 128, 0},
	{0, 0, 128, 3}, {0, 1, 128, 3}, {0, 1, 122, 3}, {1, 1, 96, 4},
	{1, 1, 75, 4}, {1, 1, 59, 4}, {1, 1, 47, 6}, {1, 1, 37, 6},
	{1, 1, 29, 6}, {1, 2, 23, 7}, {1, 2, 18, 8}, {1, 2, 15, 8},
	{1, 2, 13, 9}, {2, 3, 11, 9}, {2, 3, 10, 10}, {2, 3, 9, 10},
	{2, 4, 8, 11}, {3, 4, 7, 11}, {3, 5, 6, 12}, {3, 5, 5, 13},
	{3, 5, 4, 14}, {4, 7, 3, 15}, {5, 8, 2, 16}, {5, 9, 1, 17},
}

// edge has the parameters of the filter for an edge between two blocks.
type edge struct {
	before, after int // The largest changes of the pixels at the two sides.
	factor, flat  int // Refer to filterLimits. The unit of flat is 1/4.
	along         int // The distance between two pixels along the edge.
	across        int // The distance between two pixels across the edge.

	// The method prepare sets these.
	smoothBefore, smoothAfter bool // The pixels of a side are almost the same.
	isWeak                    bool // One of the sides is not smooth.
	most                      int  // The largest change of a pixel at the edge.
	mostStep                  int  // The limit for the step at the edge. A larger step is a part of the original picture.
}

// prepare completes the parameters from the pixels. The result is false if the filter is not necessary.
//
// Parameters:
//   - before, after: the sum of the differences between the two pixels that are nearest to the edge, for the two sides.
func (e *edge) prepare(before, after int) bool {
	e.smoothBefore, e.smoothAfter = absolute(before) < e.flat, absolute(after) < e.flat
	if !e.smoothBefore && !e.smoothAfter {
		return false
	}
	e.isWeak = !e.smoothBefore || !e.smoothAfter
	if e.isWeak {
		e.most, e.mostStep = (e.before+e.after+4)>>1>>1, 384+127
	} else {
		e.most, e.mostStep = (e.before+e.after+6)>>1, 256+127
	}
	return true
}

// change calculates the change of the two pixels at the edge. The second result is false if the filter must not
// change the pixels.
//
// Parameters:
//   - p1, p0, q0, q1: the pixels across the edge.
func (e *edge) change(p1, p0, q0, q1 int) (change int, isNecessary bool) {
	step := q0 - p0
	if step == 0 || e.factor*absolute(step) > e.mostStep {
		return 0, false
	}
	if e.isWeak {
		return limit((step+1)>>1, e.most), true
	}
	return limit((p1-q1+4*step+4)>>3, e.most), true
}

// limit limits a number to a range around zero.
//
// Parameters:
//   - v: the number.
//   - most: the largest result.
func limit(v, most int) int { return min(max(v, -most), most) }

// filterLuma filters four pixels along an edge.
//
// Parameters:
//   - pix: the pixels.
//   - at: the position of the first pixel after the edge.
func (e *edge) filterLuma(pix []byte, at int) {
	step := e.across
	before, after := 0, 0
	for i := range 4 {
		p := at + i*e.along
		before += int(pix[p-2*step]) - int(pix[p-step])
		after += int(pix[p+step]) - int(pix[p])
	}
	if !e.prepare(before, after) {
		return
	}
	mostBefore, mostAfter := e.before, e.after
	if e.isWeak {
		mostBefore, mostAfter = mostBefore>>1, mostAfter>>1
	}
	for range 4 {
		p2, p1, p0 := int(pix[at-3*step]), int(pix[at-2*step]), int(pix[at-step])
		q0, q1, q2 := int(pix[at]), int(pix[at+step]), int(pix[at+2*step])
		if change, isNecessary := e.change(p1, p0, q0, q1); isNecessary {
			pix[at-step], pix[at] = pixels.ClipUint8(p0+change), pixels.ClipUint8(q0-change)
			if e.smoothBefore && absolute(p1-p2) <= e.flat>>2 {
				pix[at-2*step] = pixels.ClipUint8(p1 - limit((p1-p0+p1-p2-change)>>1, mostBefore))
			}
			if e.smoothAfter && absolute(q1-q2) <= e.flat>>2 {
				pix[at+step] = pixels.ClipUint8(q1 - limit((q1-q0+q1-q2+change)>>1, mostAfter))
			}
		}
		at += e.along
	}
}

// filterChroma filters two pixels along an edge.
//
// Parameters: refer to [edge.filterLuma].
func (e *edge) filterChroma(pix []byte, at int) {
	step := e.across
	if !e.prepare(4*(int(pix[at-2*step])-int(pix[at-step])), 4*(int(pix[at+step])-int(pix[at]))) {
		return
	}
	for range 2 {
		p0, q0 := int(pix[at-step]), int(pix[at])
		if change, isNecessary := e.change(int(pix[at-2*step]), p0, q0, int(pix[at+step])); isNecessary {
			pix[at-step], pix[at] = pixels.ClipUint8(p0+change), pixels.ClipUint8(q0-change)
		}
		at += e.along
	}
}

// filterEdge filters 4 luma pixels along an edge, and the chroma pixels at the same position.
//
// Parameters:
//   - x, y: the position of the first pixel after the edge.
//   - before, after: the strengths of the two blocks.
//   - isHorizontal: the edge is between two rows.
func (d *decoder) filterEdge(x, y int, before, after strength, isHorizontal bool) {
	if before.level()|after.level() == 0 {
		return
	}
	limits := after.limits()
	e := edge{before: before.most(), after: after.most(), factor: int(limits[2]), flat: 4 * int(limits[3])}
	count := 1
	if before.level()|after.level() >= 2 && d.filtersChroma {
		count = len(d.current.planes)
	}
	for i := range d.current.planes[:count] {
		p := &d.current.planes[i]
		e.along, e.across = p.Stride, 1
		if isHorizontal {
			e.along, e.across = 1, p.Stride
		}
		if i == 0 {
			e.filterLuma(p.Pix, y*p.Stride+x)
		} else {
			e.filterChroma(p.Pix, y/2*p.Stride+x/2)
		}
	}
}

// filterCorner filters the edges to the left of 8x8 pixels and above them. It starts 4 pixels before their first corner, because the
// pixels to the right and below can still change.
//
// Parameters:
//   - x, y: the position of the pixels.
func (d *decoder) filterCorner(x, y int) {
	stride := d.strengthStride
	at := y/blockSize*stride + x/blockSize
	if x > 0 {
		filter := func(y, at int) { d.filterEdge(x, y, d.leftStrengths[at-1], d.leftStrengths[at], false) }
		if y > 0 {
			filter(y-blockSize, at-stride)
		}
		filter(y, at)
		if y+smallest >= d.height {
			filter(y+blockSize, at+stride)
		}
	}
	if y > 0 {
		filter := func(x, at int) { d.filterEdge(x, y, d.topStrengths[at-stride], d.topStrengths[at], true) }
		if x > 0 {
			filter(x-blockSize, at-1)
		}
		filter(x, at)
		if x+smallest >= d.width {
			filter(x+blockSize, at+1)
		}
	}
}

// setStrengths sets the strengths of a square.
//
// Parameters:
//   - x, y, size: the position and the size of the square.
//   - value: the strength.
func (d *decoder) setStrengths(x, y, size int, value strength) {
	at, count := y/blockSize*d.strengthStride+x/blockSize, size/blockSize
	last := (count - 1) * d.strengthStride
	for i := range count {
		d.topStrengths[at+i], d.topStrengths[at+last+i] = value, value
		d.leftStrengths[at+i*d.strengthStride], d.leftStrengths[at+i*d.strengthStride+count-1] = value, value
	}
}

// compareMotion finds the edges of a square with a different motion at the two sides. The strength of the other square must be zero.
//
// Parameters:
//   - x, y, size: refer to [decoder.setStrengths].
func (d *decoder) compareMotion(x, y, size int) {
	block, at := y/blockSize*d.blockStride+x/blockSize, y/blockSize*d.strengthStride+x/blockSize
	for i := range size / blockSize {
		if y > 0 && d.topStrengths[at-d.strengthStride+i].level() == 0 &&
			d.blocks[block+i].motion.isDifferent(&d.blocks[block-d.blockStride+i].motion) {
			d.topStrengths[at+i] |= 1
		}
		row, line := block+i*d.blockStride, at+i*d.strengthStride
		if x > 0 && d.leftStrengths[line-1].level() == 0 && d.blocks[row].motion.isDifferent(&d.blocks[row-1].motion) {
			d.leftStrengths[line] |= 1
		}
	}
}

// filterUnit applies the loop filter to a unit. It reads the parts of the unit in the same sequence as [row.decodeUnit].
//
// Parameters:
//   - x, y, size: the position and the size of the unit.
func (r *row) filterUnit(x, y, size int) {
	d := r.d
	if x >= d.width || y >= d.height {
		return
	}
	isSplit := r.splits[0]
	r.splits = r.splits[1:]
	if isSplit {
		half := size / 2
		for i := range 4 {
			r.filterUnit(x+i&1*half, y+i>>1*half, half)
		}
		return
	}
	u := d.unitAt(x, y)
	step := min(size, 16)
	if size == 16 && u.kind != unitIntra && !u.isWhole {
		step = smallest
	}
	for top := y; top < y+size; top += step {
		for left := x; left < x+size; left += step {
			switch {
			case u.kind == unitIntra:
				d.setStrengths(left, top, step, makeStrength(r.quantizer, 2))
			case u.kind != unitSkipped && r.coded&codedBit(left, top) != 0:
				d.setStrengths(left, top, step, makeStrength(r.quantizer, 1))
			default:
				d.setStrengths(left, top, step, makeStrength(r.quantizer, 0))
				d.compareMotion(left, top, step)
			}
			for i := 0; i < step; i += smallest {
				d.filterCorner(left+i, top)
			}
			for i := smallest; i < step; i += smallest {
				d.filterCorner(left, top+i)
			}
		}
	}
}
