// The mixture of moving blocks from two pictures.
// Copyright (c) 2014-2015 Michael Niedermayer <michaelni@gmx.at>
// Copyright (c) 2016 Davinder Singh (DSM_)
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

// Ported to Go from libavfilter/vf_minterpolate.c in FFmpeg 9.1.

package picture

import (
	"github.com/ffmpeg-go/ffmpeg/avutil"
	"github.com/ffmpeg-go/ffmpeg/internal/kernel"
	"github.com/ffmpeg-go/ffmpeg/internal/pixels"
)

// Constants for the mixture of blocks.
const (
	wholeTime  = 1024 // The distance between two frames.
	mostBlocks = 16   // The largest number of blocks for a pixel. The mixer ignores more blocks.
)

// blockMixer makes a picture between two pictures. It adds blocks that move from the first picture to the second picture. The blocks can cover
// each other. Each pixel is the mean value of all blocks at its position.
type blockMixer struct {
	width, height int
	planes        []mixedPlane
	totals        []uint32 // The sum of the weights for each pixel.
	counts        []uint8  // The number of blocks for each pixel, or nil if there are never too many blocks.
	time          int      // The time of the new picture, from 0 to wholeTime.
	allowed       []uint32 // Memory for a row of weights.
	sampled       []uint32 // Memory for a row of weights of a smaller plane.
	edges         [2][]uint8
}

// mixedPlane is a plane of the new picture.
type mixedPlane struct {
	first, second  pixels.RowSet
	shiftX, shiftY int      // The plane is smaller than the picture by these powers of two.
	sums           []uint32 // The sum of the values for each pixel, multiplied by their weights and by wholeTime.
}

// newBlockMixer returns a mixer for a format.
//
// Parameters:
//   - format: the pixel format. The values must have 8 bits.
//   - width, height: the size of the pictures.
//   - count: count the blocks for each pixel.
func newBlockMixer(format avutil.PixelFormat, width, height int, count bool) *blockMixer {
	d := format.Descriptor()
	m := &blockMixer{
		width: width, height: height, planes: make([]mixedPlane, d.Planes()), totals: make([]uint32, width*height),
		allowed: make([]uint32, width), sampled: make([]uint32, width), edges: [2][]uint8{make([]uint8, width), make([]uint8, width)},
	}
	if count {
		m.counts = make([]uint8, width*height)
	}
	for i := range m.planes {
		p := &m.planes[i]
		if i == 1 || i == 2 {
			p.shiftX, p.shiftY = d.ChromaShiftX, d.ChromaShiftY
		}
		p.sums = make([]uint32, d.PlaneWidth(i, width)*d.PlaneHeight(i, height))
	}
	return m
}

// start starts a new picture.
//
// Parameters:
//   - first, second: the pictures before and after the new picture.
//   - time: the time of the new picture, from 0 to wholeTime.
func (m *blockMixer) start(first, second *avutil.Frame, time int) {
	m.time = time
	clear(m.totals)
	clear(m.counts)
	a, b := pixels.PlaneRows(first), pixels.PlaneRows(second)
	for i := range m.planes {
		m.planes[i].first, m.planes[i].second = a[i], b[i]
		clear(m.planes[i].sums)
	}
}

// add adds a square block. The last column and the last row of the picture get no blocks, as in FFmpeg.
//
// Parameters:
//   - corner: the position of the block in the new picture. It can be out of the picture.
//   - size: the width of the block.
//   - weights: the weight of each pixel of the block.
//   - move: the movement from the second picture to the first picture.
func (m *blockMixer) add(corner position, size int, weights []uint32, move position) {
	toFirst := position{move.x * m.time / wholeTime, move.y * m.time / wholeTime}
	toSecond := position{-move.x * (wholeTime - m.time) / wholeTime, -move.y * (wholeTime - m.time) / wholeTime}
	left, right := max(corner.x, 0), min(corner.x+size, m.width-1)
	if left >= right {
		return
	}
	for y := max(corner.y, 0); y < min(corner.y+size, m.height-1); y++ {
		row := weights[(y-corner.y)*size+left-corner.x:][:right-left]
		if m.counts != nil {
			row = m.limit(row, m.counts[y*m.width+left:])
		}
		addWeights.Best(m.totals[y*m.width+left:][:len(row)], row)
		for i := range m.planes {
			m.planes[i].addRow(m, row, position{left, y}, toFirst, toSecond)
		}
	}
}

// limit returns a row of weights without the pixels that have too many blocks.
//
// Parameters:
//   - weights: the weights.
//   - counts: the number of blocks for each pixel. The function counts the new block.
func (m *blockMixer) limit(weights []uint32, counts []uint8) []uint32 {
	result, counts := m.allowed[:len(weights)], counts[:len(weights)]
	for x, weight := range weights {
		if counts[x] == mostBlocks {
			weight = 0
		}
		if result[x] = weight; weight != 0 {
			counts[x]++
		}
	}
	return result
}

// addRow adds one row of a block to a plane. For a smaller plane, only the last pixel of each group of pixels is important.
//
// Parameters:
//   - m: the mixer.
//   - weights: the weights for the pixels of the picture.
//   - start: the position of the first weight.
//   - toFirst, toSecond: the movements to the two pictures.
func (p *mixedPlane) addRow(m *blockMixer, weights []uint32, start, toFirst, toSecond position) {
	stepX, stepY := 1<<p.shiftX, 1<<p.shiftY
	if (start.y+1)%stepY != 0 {
		return
	}
	left, right := start.x>>p.shiftX, (start.x+len(weights))>>p.shiftX
	if left >= right {
		return
	}
	if stepX > 1 {
		all := weights
		weights = m.sampled[:right-left]
		for i := range weights {
			weights[i] = all[(left+i+1)*stepX-1-start.x]
		}
	}
	a := p.row(p.first, m, toFirst, start.y, left, right, m.edges[0])
	b := p.row(p.second, m, toSecond, start.y, left, right, m.edges[1])
	addMixedRow.Best(p.sums[(start.y>>p.shiftY)*p.first.Width+left:][:right-left], weights, a, b, wholeTime-m.time)
}

// row returns a part of a row at a different position. It repeats the edges of the picture.
//
// Parameters:
//   - rows: the plane of the picture.
//   - m: the mixer.
//   - move: the movement in pixels of the picture.
//   - y: the row in the picture.
//   - left, right: the limits of the part in the plane.
//   - memory: the function can use this memory for the result.
func (p *mixedPlane) row(rows pixels.RowSet, m *blockMixer, move position, y, left, right int, memory []uint8) []uint8 {
	stepX, stepY := 1<<p.shiftX, 1<<p.shiftY
	moveY := min(max(move.y, -y), m.height-1-y)
	row := rows.Row(y>>p.shiftY + moveY/stepY)
	firstX, lastX := (left+1)*stepX-1, right*stepX-1
	if firstX+move.x >= 0 && lastX+move.x < m.width {
		return row[left+move.x/stepX:][:right-left]
	}
	memory = memory[:right-left]
	for i := range memory {
		x := firstX + i*stepX
		memory[i] = row[left+i+min(max(move.x, -x), m.width-1-x)/stepX]
	}
	return memory
}

// finish calculates the picture. A pixel without a block is the mixture of the pixels at the same position.
//
// Parameters:
//   - out: receives the picture.
func (m *blockMixer) finish(out *avutil.Frame) {
	for i, dst := range pixels.PlaneRows(out) {
		p := &m.planes[i]
		stepX, stepY := 1<<p.shiftX, 1<<p.shiftY
		for y := range dst.Height {
			totals := m.totals[min((y+1)*stepY, m.height)*m.width-m.width:][:m.width]
			if stepX > 1 {
				all := totals
				totals = m.sampled[:dst.Width]
				for x := range totals {
					totals[x] = all[min((x+1)*stepX, m.width)-1]
				}
			}
			row, a, b := dst.Row(y), p.first.Row(y), p.second.Row(y)
			divideRow.Best(row, p.sums[y*dst.Width:][:dst.Width], totals)
			for x, total := range totals {
				if total == 0 {
					row[x] = uint8((int(a[x])*(wholeTime-m.time) + int(b[x])*m.time + wholeTime/2) / wholeTime)
				}
			}
		}
	}
}

// These functions have versions with vectors.
var (
	addWeights  = kernel.New(addWeightsPlain)
	addMixedRow = kernel.New(addMixedRowPlain)
	divideRow   = kernel.New(divideRowPlain)
	mixTimeRows = kernel.New(mixTimeRowsPlain)
)

// addWeightsPlain adds the values of a row to a different row.
//
// Parameters:
//   - dst: the row to change.
//   - src: the values to add.
func addWeightsPlain(dst, src []uint32) {
	src = src[:len(dst)]
	for x := range dst {
		dst[x] += src[x]
	}
}

// addMixedRowPlain mixes two rows, multiplies the result by weights, and adds it to the sums.
//
// Parameters:
//   - sums: the sums.
//   - weights: the weight of each pixel.
//   - a, b: the rows.
//   - part: the quantity of a, from 0 to wholeTime.
func addMixedRowPlain(sums, weights []uint32, a, b []uint8, part int) {
	weights, a, b = weights[:len(sums)], a[:len(sums)], b[:len(sums)]
	for x := range sums {
		sums[x] += weights[x] * (uint32(a[x])*uint32(part) + uint32(b[x])*uint32(wholeTime-part))
	}
}

// divideRowPlain divides the sums by the weights. The unit of the sums is 1/wholeTime.
//
// Parameters:
//   - dst: receives the values. The function does not change the pixels that have no weight.
//   - sums: the sums.
//   - totals: the sums of the weights.
func divideRowPlain(dst []uint8, sums, totals []uint32) {
	sums, totals = sums[:len(dst)], totals[:len(dst)]
	for x := range dst {
		if total := totals[x]; total != 0 {
			dst[x] = uint8((sums[x] + total*(wholeTime/2)) / (total * wholeTime))
		}
	}
}

// mixTimeRowsPlain mixes two rows.
//
// Parameters:
//   - dst: receives the result.
//   - a, b: the rows.
//   - part: the quantity of a, from 0 to wholeTime.
func mixTimeRowsPlain(dst, a, b []uint8, part int) {
	a, b = a[:len(dst)], b[:len(dst)]
	for x := range dst {
		dst[x] = uint8((int(a[x])*part + int(b[x])*(wholeTime-part) + wholeTime/2) / wholeTime)
	}
}
