// Prediction from adjacent samples for the VP9 decoder
// Copyright (C) 2013 Ronald S. Bultje <rsbultje gmail com>
// Copyright (C) 2013 Clément Bœsch <u pkh me>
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

// Ported to Go from libavcodec/vp9recon.c and vp9dsp_template.c in FFmpeg 9.1.

package vp9

// edge has the samples around a transform block, in one line: first the samples at the left side from the last row to the first
// row, then the corner, and then the samples above. Samples that are not available have a replacement.
type edge[P sample] struct {
	line     [32 + 1 + 32 + 8]P
	length   int // The size of the block.
	hasAbove bool
	hasLeft  bool
}

// corner is the position of the corner in the line.
const corner = 32

// above returns the samples above the block.
func (e *edge[P]) above() []P { return e.line[corner+1:][:e.length] }

// left returns the samples at the left side of the block. The first one is from the last row.
func (e *edge[P]) left() []P { return e.line[corner-e.length : corner] }

// transformPlace is the position of a transform block.
type transformPlace struct {
	plane, x, y int // The position in the block, in units of 4 samples.
	size        int // The size of the transform.
}

// readEdge finds the samples around a transform block.
//
// Parameters:
//   - t: the tile. Its fields show the current block.
//   - at: the position of the transform block.
//   - pix, stride: the plane.
//   - start: the position of the transform block in the plane.
func (p *samplePainter[P]) readEdge(t *tile, at transformPlace, pix []P, start, stride int) {
	e := &p.edge
	b := &t.block
	length := 4 << uint(at.size)
	e.length = length
	e.hasAbove, e.hasLeft = b.row > 0 || at.y > 0, b.column > t.start || at.x > 0
	across, down := t.units(at.plane)
	middle := P((p.most + 1) / 2)

	above := e.line[corner+1:][:length+4]
	if e.hasAbove {
		row, first := pix, start-stride
		if b.row&7 == 0 && at.y == 0 {
			// The loop filter has changed the samples in the picture. These are the samples before that.
			row, first = samplesOf[P](t.lines)[at.plane], 4*(across*b.column+at.x)
		}
		available := 4 * (across*(t.columns-b.column) - at.x)
		count := copy(above[:length], row[first:][:min(length, available)])
		for i := count; i < length; i++ {
			above[i] = above[count-1]
		}
		if length == 4 {
			if at.x < across*b.width-1 && available >= 8 {
				copy(above[4:], row[first+4:][:4])
			} else {
				above[4], above[5], above[6], above[7] = above[3], above[3], above[3], above[3]
			}
		}
		e.line[corner] = middle + 1
		if e.hasLeft {
			e.line[corner] = row[first-1]
		}
	} else {
		for i := range above {
			above[i] = middle - 1
		}
		e.line[corner] = middle - 1
	}

	left := e.left()
	if !e.hasLeft {
		for i := range left {
			left[i] = middle + 1
		}
		return
	}
	available := min(length, 4*(down*(t.rows-b.row)-at.y))
	for i := range available {
		left[length-1-i] = pix[start+i*stride-1]
	}
	for i := range left[:length-available] {
		left[i] = left[length-available]
	}
}

// predict makes the samples of a transform block from the samples around it.
//
// Parameters:
//   - dst: the output.
//   - mode: the mode.
func (p *samplePainter[P]) predict(dst area[P], mode int) {
	e := &p.edge
	length := e.length
	switch mode {
	case modeVertical:
		for y := range length {
			copy(dst.pix[y*dst.stride:], e.above())
		}
	case modeHorizontal:
		left := e.left()
		for y := range length {
			fill(dst.pix[y*dst.stride:][:length], left[length-1-y])
		}
	case modeMean:
		first := dst.pix[:length]
		fill(first, p.mean())
		for y := 1; y < length; y++ {
			copy(dst.pix[y*dst.stride:], first)
		}
	case modeGradient:
		p.gradient(dst, e, p.most)
	default:
		predictDirection(dst, e, mode)
	}
}

// fill changes all samples of a row to one value.
//
// Parameters:
//   - row: the samples.
//   - value: the value.
func fill[P sample](row []P, value P) {
	const start = 8
	for i := range row[:min(start, len(row))] {
		row[i] = value
	}
	for n := start; n < len(row); n *= 2 { // Each copy makes the part with the value two times longer.
		copy(row[n:], row[:n])
	}
}

// mean returns the mean value of the samples that are available around the block.
func (p *samplePainter[P]) mean() P {
	e := &p.edge
	total, count := 0, 0
	add := func(samples []P) {
		for _, v := range samples {
			total += int(v)
		}
		count += len(samples)
	}
	if e.hasAbove {
		add(e.above())
	}
	if e.hasLeft {
		add(e.left())
	}
	if count == 0 {
		return P((p.most + 1) / 2)
	}
	return P((total + count/2) / count)
}

// predictGradient adds the horizontal and vertical changes of the samples around the block.
//
// Parameters:
//   - dst: the output.
//   - e: the samples around the block.
//   - most: the largest value of a sample.
func predictGradient[P sample](dst area[P], e *edge[P], most int32) {
	above, left := e.above(), e.left()
	for y := range e.length {
		change := int32(left[e.length-1-y]) - int32(e.line[corner])
		row := dst.pix[y*dst.stride:][:e.length]
		for x, v := range above {
			row[x] = limit[P](int32(v)+change, most)
		}
	}
}

// mean2 returns the mean value of two samples.
//
// Parameters:
//   - a, b: the samples.
func mean2[P sample](a, b P) P { return P((uint32(a) + uint32(b) + 1) >> 1) }

// mean3 returns the mean value of three samples. The second one has two times the weight.
//
// Parameters:
//   - a, b, c: the samples.
func mean3[P sample](a, b, c P) P { return P((uint32(a) + 2*uint32(b) + uint32(c) + 2) >> 2) }

// predictDirection continues the samples around the block along a line that is not horizontal or vertical. Each row of the
// output is a part of a list of smooth samples. The start of the part changes from row to row.
//
// Parameters:
//   - dst: the output.
//   - e: the samples around the block.
//   - mode: the direction.
func predictDirection[P sample](dst area[P], e *edge[P], mode int) {
	n := e.length
	around := e.line[corner-n:]
	var list, odd [3*32 + 8]P // The list for the odd rows is different for directions that are near the vertical one.
	row := func(y int, samples []P) { copy(dst.pix[y*dst.stride:][:n], samples) }
	switch mode {
	case modeDownLeft, modeVerticalLeft:
		var above [2*32 + 2]P
		copy(above[:], e.line[corner+1:][:n])
		if n == 4 {
			copy(above[4:8], e.line[corner+5:])
		} else {
			fill(above[n:2*n], above[n-1])
		}
		above[2*n], above[2*n+1] = above[2*n-1], above[2*n-1]
		for i := range 2 * n {
			list[i], odd[i] = mean2(above[i], above[i+1]), mean3(above[i], above[i+1], above[i+2])
		}
		if mode == modeVerticalLeft {
			for y := 0; y < n; y += 2 {
				row(y, list[y/2:])
				row(y+1, odd[y/2:])
			}
			return
		}
		odd[2*n-2] = above[2*n-1]
		for y := range n {
			row(y, odd[y:])
		}
	case modeDownRight:
		for i := range 2*n - 1 {
			list[i] = mean3(around[i], around[i+1], around[i+2])
		}
		for y := range n {
			row(y, list[n-1-y:])
		}
	case modeVerticalRight:
		// The samples above give the values from the index n/2-1. The samples at the left side give the other values.
		half := n/2 - 1
		for i := range n {
			list[half+i], odd[half+i] = mean2(around[n+i], around[n+i+1]), mean3(around[n+i-1], around[n+i], around[n+i+1])
		}
		for i := 1; i <= half; i++ {
			list[half-i] = mean3(around[n-2*i], around[n-2*i+1], around[n-2*i+2])
			odd[half-i] = mean3(around[n-2*i-1], around[n-2*i], around[n-2*i+1])
		}
		for y := 0; y < n; y += 2 {
			row(y, list[half-y/2:])
			row(y+1, odd[half-y/2:])
		}
	case modeHorizontalDown:
		for i := range n {
			list[2*i], list[2*i+1] = mean2(around[i], around[i+1]), mean3(around[i], around[i+1], around[i+2])
		}
		for i := range n - 2 {
			list[2*n+i] = mean3(around[n+i], around[n+i+1], around[n+i+2])
		}
		for y := range n {
			row(y, list[2*(n-1-y):])
		}
	case modeHorizontalUp:
		var left [32 + 2]P // From the first row to the last row.
		for i := range n {
			left[i] = around[n-1-i]
		}
		left[n], left[n+1] = left[n-1], left[n-1]
		for i := range n {
			list[2*i], list[2*i+1] = mean2(left[i], left[i+1]), mean3(left[i], left[i+1], left[i+2])
		}
		fill(list[2*n:3*n], left[n-1])
		for y := range n {
			row(y, list[2*y:])
		}
	}
}
