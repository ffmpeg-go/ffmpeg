// Prediction of VP7 and VP8 macroblocks
// Copyright (C) 2010 David Conrad
// Copyright (C) 2010 Ronald S. Bultje
// Copyright (C) 2010 Fiona Glaser
// Copyright (C) 2012 Daniel Kang
// Copyright (C) 2014 Peter Ross
// Copyright (c) 2003-2011 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libavcodec/vp8.c, h264pred.c and h264pred_template.c in FFmpeg 9.1.

package vp8

import (
	"encoding/binary"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec/blocks"
)

// These are the sizes of the temporary memory for a macroblock and the pixels around it.
const (
	workStride = 32
	workStart  = workStride + 8 // The position of the first pixel of the macroblock.

	outsideStride = 32 // For blocks that are partly outside of a frame.
	outsideRows   = 16 + 5
)

// workspace has temporary memory.
type workspace struct {
	inside  [17 * workStride]uint8
	outside [outsideRows * outsideStride]uint8
	middle  [outsideRows * 16]uint8 // The result of the horizontal filter.
}

// keepLines keeps the last pixels of a row of macroblocks for the next row.
//
// Parameters:
//   - r: the frame.
//   - y: the number of the row.
func (d *decoder) keepLines(r *reference, y int) {
	for plane := range d.lines {
		p := &r.planes[plane]
		size := p.Height / d.rows
		line := d.lines[plane]
		line[0] = d.rules.left
		copy(line[1:1+p.Width], p.Pix[(y*size+size-1)*p.Stride:])
		last := line[p.Width]
		copy(line[1+p.Width:], []uint8{last, last, last, last})
	}
}

// predictInside makes the pixels of a macroblock from the pixels around it, and adds the coefficients.
//
// Parameters:
//   - r: the frame.
//   - m: the macroblock.
//   - x, y: its position.
func (d *decoder) predictInside(r *reference, m *macroblock, x, y int) {
	work := d.work.inside[:]
	for plane := range r.planes {
		// The mode operates on a copy of the pixels around the macroblock.
		p := &r.planes[plane]
		size, mode := 16>>min(plane, 1), m.chromaMode
		if plane == 0 {
			mode = m.mode
		}
		copy(work[workStart-workStride-1:][:1+size+4], d.lines[plane][x*size:])
		out := p.Pix[d.offset(r, plane, x, y):]
		if x > 0 {
			left := p.Pix[d.offset(r, plane, x, y)-1:]
			for i := range size {
				work[workStart+i*workStride-1] = left[i*p.Stride]
			}
		} else {
			for i := range size {
				work[workStart+i*workStride-1] = d.rules.left
			}
		}

		if mode == modeSmall {
			d.predictSmall(m)
		} else {
			predictSquare(work, size, mode, y > 0, x > 0)
			if !m.skip {
				d.addResidue(plane, work[workStart:], workStride)
			}
		}
		blocks.CopyBlock(out, work[workStart:], p.Stride, workStride, size, size)
	}
}

// predictSquare predicts all pixels of a macroblock in one plane.
//
// Parameters:
//   - work: refer to [workspace].
//   - size: the number of columns and rows.
//   - mode: the mode.
//   - hasAbove, hasLeft: the pixels above and to the left are in the frame.
func predictSquare(work []uint8, size int, mode uint8, hasAbove, hasLeft bool) {
	above := work[workStart-workStride:][:size]
	row := func(y int) []uint8 { return work[workStart+y*workStride:][:size] }
	left := func(y int) uint8 { return work[workStart+y*workStride-1] }
	switch mode {
	case modeMean:
		sum, count := 0, 0
		if hasAbove {
			for _, v := range above {
				sum += int(v)
			}
			count = size
		}
		if hasLeft {
			for y := range size {
				sum += int(left(y))
			}
			count += size
		}
		mean := uint8(128)
		if count > 0 {
			mean = uint8((sum + count/2) / count)
		}
		for y := range size {
			fill(row(y), mean)
		}
	case modeHorizontal:
		for y := range size {
			fill(row(y), left(y))
		}
	case modeVertical:
		for y := range size {
			copy(row(y), above)
		}
	default:
		corner := int32(work[workStart-workStride-1])
		for y := range size {
			change, out := int32(left(y))-corner, row(y)
			for x, v := range above {
				out[x] = clip(int32(v) + change)
			}
		}
	}
}

// fill sets all pixels of a row to a value.
//
// Parameters:
//   - row: the pixels. Their number is a multiple of 8.
//   - value: the value.
func fill(row []uint8, value uint8) {
	const everyByte = math.MaxUint64 / 255
	for i := 0; i < len(row); i += 8 {
		binary.LittleEndian.PutUint64(row[i:], uint64(value)*everyByte)
	}
}

// predictSmall predicts the small luma blocks of a macroblock in turn, and adds the coefficients.
//
// Parameters:
//   - m: the macroblock.
func (d *decoder) predictSmall(m *macroblock) {
	work := d.work.inside[:]
	// The blocks at the right side use the pixels of the row above the macroblock.
	for y := 4; y < 16; y += 4 {
		copy(work[workStart+(y-1)*workStride+16:][:4], work[workStart-workStride+16:])
	}
	for i, mode := range m.smallModes {
		at := workStart + i>>2*4*workStride + i&3*4
		predictBlock(work, at, mode)
		if !m.skip {
			d.addBlock(i>>2, i&3, work[at:], workStride)
		}
	}
}

// smooth2 returns the average of two values.
func smooth2(a, b uint8) uint8 { return uint8((uint32(a) + uint32(b) + 1) >> 1) }

// smooth3 returns the average of three values. The value in the middle has twice the weight.
func smooth3(a, b, c uint8) uint8 { return uint8((uint32(a) + 2*uint32(b) + uint32(c) + 2) >> 2) }

// four returns four equal values.
func four(v uint8) [4]uint8 { return [4]uint8{v, v, v, v} }

// predictBlock predicts a block of 4x4 pixels.
//
// Parameters:
//   - work: refer to [workspace].
//   - at: the position of the block.
//   - mode: the mode.
func predictBlock(work []uint8, at int, mode uint8) {
	// The pixels around the block, from the last one at the left side to the last one at the right side above.
	const corner = 4
	var e [corner + 9]uint8
	above := work[at-workStride-1:][:9]
	for i := range 4 {
		e[i] = work[at+(3-i)*workStride-1]
	}
	copy(e[corner:], above)

	out := work[at:][:3*workStride+4]
	row0, row1 := (*[4]uint8)(out), (*[4]uint8)(out[workStride:])
	row2, row3 := (*[4]uint8)(out[2*workStride:]), (*[4]uint8)(out[3*workStride:])
	smooth := func(i int) uint8 { return smooth3(e[i-1], e[i], e[i+1]) }
	switch mode {
	case smallMean:
		sum := uint32(4)
		for i := range 4 {
			sum += uint32(e[i]) + uint32(e[corner+1+i])
		}
		*row0 = four(uint8(sum >> 3))
		*row1, *row2, *row3 = *row0, *row0, *row0
	case smallGradient:
		for y, row := range []*[4]uint8{row0, row1, row2, row3} {
			change := int32(e[3-y]) - int32(e[corner])
			for x := range row {
				row[x] = clip(int32(e[corner+1+x]) + change)
			}
		}
	case smallVertical:
		*row0 = [4]uint8{smooth(corner + 1), smooth(corner + 2), smooth(corner + 3), smooth(corner + 4)}
		*row1, *row2, *row3 = *row0, *row0, *row0
	case smallHorizontal:
		*row0, *row1, *row2 = four(smooth(3)), four(smooth(2)), four(smooth(1))
		*row3 = four(smooth3(e[1], e[0], e[0]))
	case smallDownLeft:
		var line [7]uint8
		for i := range 6 {
			line[i] = smooth(corner + 2 + i)
		}
		line[6] = smooth3(e[corner+7], e[corner+8], e[corner+8])
		copy(row0[:], line[:])
		copy(row1[:], line[1:])
		copy(row2[:], line[2:])
		copy(row3[:], line[3:])
	case smallDownRight:
		var line [7]uint8
		for i := range line {
			line[i] = smooth(1 + i)
		}
		copy(row0[:], line[3:])
		copy(row1[:], line[2:])
		copy(row2[:], line[1:])
		copy(row3[:], line[:])
	case smallVerticalRight:
		*row0 = [4]uint8{smooth2(e[4], e[5]), smooth2(e[5], e[6]), smooth2(e[6], e[7]), smooth2(e[7], e[8])}
		*row1 = [4]uint8{smooth(4), smooth(5), smooth(6), smooth(7)}
		*row2 = [4]uint8{smooth(3), row0[0], row0[1], row0[2]}
		*row3 = [4]uint8{smooth(2), row1[0], row1[1], row1[2]}
	case smallHorizontalDown:
		*row3 = [4]uint8{smooth2(e[0], e[1]), smooth(1), smooth2(e[1], e[2]), smooth(2)}
		*row2 = [4]uint8{row3[2], row3[3], smooth2(e[2], e[3]), smooth(3)}
		*row1 = [4]uint8{row2[2], row2[3], smooth2(e[3], e[4]), smooth(4)}
		*row0 = [4]uint8{row1[2], row1[3], smooth(5), smooth(6)}
	case smallVerticalLeft:
		t := (*[8]uint8)(e[corner+1:])
		*row0 = [4]uint8{smooth2(t[0], t[1]), smooth2(t[1], t[2]), smooth2(t[2], t[3]), smooth2(t[3], t[4])}
		*row1 = [4]uint8{smooth3(t[0], t[1], t[2]), smooth3(t[1], t[2], t[3]), smooth3(t[2], t[3], t[4]), smooth3(t[3], t[4], t[5])}
		// The last pixels are different from those of H.264.
		*row2 = [4]uint8{row0[1], row0[2], row0[3], smooth3(t[4], t[5], t[6])}
		*row3 = [4]uint8{row1[1], row1[2], row1[3], smooth3(t[5], t[6], t[7])}
	case smallHorizontalUp:
		last := e[0]
		*row0 = [4]uint8{smooth2(e[3], e[2]), smooth(2), smooth2(e[2], e[1]), smooth(1)}
		*row1 = [4]uint8{row0[2], row0[3], smooth2(e[1], last), smooth3(e[1], last, last)}
		*row2 = [4]uint8{row1[2], row1[3], last, last}
		*row3 = four(last)
	}
}

// mover has the filters for vectors that do not point to a complete pixel.
type mover struct {
	filters *[8]blocks.Taps
	isWhole bool // The vectors for chroma always point to a complete pixel.
}

// predictFrom makes the pixels of a macroblock from a different frame.
//
// Parameters:
//   - r: gets the pixels.
//   - m: the macroblock.
//   - x, y: its position.
func (d *decoder) predictFrom(r *reference, m *macroblock, x, y int) {
	source := d.references[m.reference]
	// move predicts all planes of a part.
	move := func(column, row, width, height int, v vector) {
		d.move(r, source, 0, 16*x+column, 16*y+row, width, height, vector{2 * (v.x & 3), 2 * (v.y & 3)}, int(v.x>>2), int(v.y>>2))
		d.moveChroma(r, source, 8*x+column/2, 8*y+row/2, width/2, height/2, v)
	}
	v := &m.vectors
	switch m.split {
	case splitNone:
		move(0, 0, 16, 16, m.vector)
	case splitRows:
		move(0, 0, 16, 8, v[0])
		move(0, 8, 16, 8, v[1])
	case splitColumns:
		move(0, 0, 8, 16, v[0])
		move(8, 0, 8, 16, v[1])
	case splitQuarters:
		for i := range 4 {
			move(i&1*8, i>>1*8, 8, 8, v[i])
		}
	case splitSmall:
		for i, v := range v {
			d.move(r, source, 0, 16*x+i&3*4, 16*y+i>>2*4, 4, 4, vector{2 * (v.x & 3), 2 * (v.y & 3)}, int(v.x>>2), int(v.y>>2))
		}
		// mean returns the average of four components. It rounds a half away from zero.
		mean := func(a, b, c, d int16) int16 {
			sum := int32(a + b + c + d)
			return int16((sum + 2 + sum>>31) >> 2)
		}
		for i := range 4 {
			first := i>>1*8 + i&1*2
			a, b, c, e := v[first], v[first+1], v[first+4], v[first+5]
			d.moveChroma(r, source, 8*x+i&1*4, 8*y+i>>1*4, 4, 4, vector{mean(a.x, b.x, c.x, e.x), mean(a.y, b.y, c.y, e.y)})
		}
	}
}

// moveChroma predicts a block in the two planes of chroma.
//
// Parameters:
//   - r, source, x, y, width, height: refer to [decoder.move].
//   - v: the vector, in units of 1/8 pixel.
func (d *decoder) moveChroma(r, source *reference, x, y, width, height int, v vector) {
	if d.mover.isWhole {
		v.x, v.y = v.x&^7, v.y&^7
	}
	for plane := 1; plane < 3; plane++ {
		d.move(r, source, plane, x, y, width, height, vector{v.x & 7, v.y & 7}, int(v.x>>3), int(v.y>>3))
	}
}

// move predicts a block in one plane.
//
// Parameters:
//   - r: gets the pixels.
//   - source: the frame that predicts them.
//   - plane: the number of the plane.
//   - x, y: the position of the block.
//   - width, height: the size of the block.
//   - part: the part of the vector that is less than one pixel, in units of 1/8 pixel.
//   - right, down: the complete pixels of the vector.
func (d *decoder) move(r, source *reference, plane, x, y, width, height int, part vector, right, down int) {
	to, from := &r.planes[plane], &source.planes[plane]
	dst := to.Pix[y*to.Stride+x:]
	x, y = x+right, y+down
	filters, spare := d.mover.filters, d.work.outside[:]
	const before, after = 2, 3 // The filter uses more pixels.
	switch {
	case part == vector{}:
		src, stride := from.Block(x, y, width, height, spare, outsideStride)
		blocks.CopyBlock(dst, src, to.Stride, stride, width, height)
	case part.y == 0:
		src, stride := from.Block(x-before, y, width+before+after, height, spare, outsideStride)
		blocks.Interpolator.Best(dst, src, to.Stride, stride, 1, width, height, &filters[part.x])
	case part.x == 0:
		src, stride := from.Block(x, y-before, width, height+before+after, spare, outsideStride)
		blocks.Interpolator.Best(dst, src, to.Stride, stride, stride, width, height, &filters[part.y])
	default:
		src, stride := from.Block(x-before, y-before, width+before+after, height+before+after, spare, outsideStride)
		middle := d.work.middle[:]
		blocks.Interpolator.Best(middle, src, 16, stride, 1, width, height+before+after, &filters[part.x])
		blocks.Interpolator.Best(dst, middle, to.Stride, 16, 16, width, height, &filters[part.y])
	}
}
