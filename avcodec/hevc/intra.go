// HEVC prediction from adjacent samples
// Copyright (C) 2012 - 2013 Guillaume Martres
// Copyright (C) 2012 - 2013 Mickael Raulet
// Copyright (C) 2012 - 2013 Gildas Cocherel
// Copyright (C) 2012 - 2013 Wassim Hamidouche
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

// Ported to Go from libavcodec/hevc/pred_template.c in FFmpeg 9.1.

package hevc

import "slices"

// These are the modes that do not only use a direction, and the two directions along the axes. The other modes, from 2 to 34, also
// are directions.
const (
	modePlane      = 0
	modeMean       = 1
	modeHorizontal = 10
	modeVertical   = 26
)

// angles gives the distance that each direction moves for 32 samples, from mode 2.
var angles = [33]int8{
	32, 26, 21, 17, 13, 9, 5, 2, 0, -2, -5, -9, -13, -17, -21, -26, -32,
	-26, -21, -17, -13, -9, -5, -2, 0, 2, 5, 9, 13, 17, 21, 26, 32,
}

// inverseAngles gives 8192 divided by the angle, for the modes from 11 to 25.
var inverseAngles = [15]int32{-4096, -1638, -910, -630, -482, -390, -315, -256, -315, -390, -482, -630, -910, -1638, -4096}

// corner is the index of the sample at the upper left of a block in a [border].
const corner = 64

// border has the samples adjacent to a block. The samples to the left are in front of the corner, from the bottom to the top. The
// samples above are after the corner, from left to right.
type border[P sample] [2*corner + 1]P

// paintIntra makes the prediction of a block from the adjacent samples.
//
// Parameters:
//   - t: the state of the picture.
//   - plane: the plane.
//   - x, y: the position in samples of luma.
//   - bits: the logarithm of the size of the block in samples of the plane.
//   - mode: the mode.
func (p *samplePainter[P]) paintIntra(t *tree, plane, x, y int, bits uint, mode uint8) {
	size := 1 << bits
	dst := p.at(t, plane, x, y)
	p.collect(t, plane, x, y, size)
	border := &p.border
	if (plane == 0 || t.chroma == 3) && size != 4 && !t.sps.RangeExtension.IntraSmoothingDisabledFlag && needsSmoothing(mode, bits) {
		border = p.smooth(t, plane == 0, size)
	}
	hasEdges := plane == 0 && size < 32
	switch mode {
	case modePlane:
		p.fillPlane(dst, border, bits)
	case modeMean:
		fillMean(dst, border, bits, hasEdges)
	default:
		p.fillDirection(dst, border, size, int(mode), hasEdges, t.depth)
	}
}

// needsSmoothing tells if the adjacent samples need a filter before the prediction.
//
// Parameters:
//   - mode: the mode.
//   - bits: the logarithm of the size of the block.
func needsSmoothing(mode uint8, bits uint) bool {
	if mode == modeMean {
		return false
	}
	distance := min(max(int(mode)-modeVertical, modeVertical-int(mode)), max(int(mode)-modeHorizontal, modeHorizontal-int(mode)))
	return distance > [3]int{7, 1, 0}[bits-3]
}

// smooth applies the filter to the adjacent samples.
//
// Parameters:
//   - t: the state of the picture.
//   - canBeStrong: true if the filter can replace the samples with straight lines.
//   - size: the size of the block.
func (p *samplePainter[P]) smooth(t *tree, canBeStrong bool, size int) *border[P] {
	src, dst := &p.border, &p.smoothed
	low, high := corner-2*size, corner+2*size
	if canBeStrong && size == 32 && t.sps.StrongIntraSmoothingEnabledFlag {
		first, middle, last := int32(src[low]), int32(src[corner]), int32(src[high])
		isStraight := func(end, center int32) bool {
			bend := middle + end - 2*center
			return max(bend, -bend) < 1<<uint(t.depth-5)
		}
		if isStraight(last, int32(src[corner+32])) && isStraight(first, int32(src[corner-32])) {
			for i := range int32(64) {
				dst[i] = P(((64-i)*first + i*middle + 32) >> 6)
				dst[corner+i] = P(((64-i)*middle + i*last + 32) >> 6)
			}
			dst[high] = src[high]
			return dst
		}
	}
	dst[low], dst[high] = src[low], src[high]
	before, at := uint32(src[low]), uint32(src[low+1])
	for i, v := range src[low+2 : high+1] {
		after := uint32(v)
		dst[low+1+i] = P((before + 2*at + after + 2) >> 2)
		before, at = at, after
	}
	return dst
}

// collect copies the adjacent samples to the border. It also calculates the samples that are not available.
//
// Parameters:
//   - t: the state of the picture.
//   - plane: the plane.
//   - x, y: the position in samples of luma.
//   - size: the size of the block in samples of the plane.
func (p *samplePainter[P]) collect(t *tree, plane, x, y, size int) {
	shiftX, shiftY := t.shiftX[plane], t.shiftY[plane]
	width, height := size<<shiftX, size<<shiftY
	right, below := x+width, y+height
	n := t.findNeighbors(x, y, width, height)
	n.belowLeft = n.belowLeft && t.isBefore(x, y, x-1, below)
	n.aboveRight = n.aboveRightInside && t.isBefore(x, y, right, y-1)

	pix, stride := p.planes[plane], t.picture.strides[plane]
	origin := y>>shiftY*stride + x>>shiftX
	border := &p.border
	// The samples from first to last are correct.
	column := func(first, count int) {
		at := origin + first*stride - 1
		out := border[corner-first-count : corner-first]
		for i := count - 1; i >= 0; i-- {
			out[i] = pix[at]
			at += stride
		}
	}
	countBelow := (min(below+height, t.height) - below) >> shiftY
	countRight := (min(right+width, t.width) - right) >> shiftX
	if n.belowLeft {
		column(size, countBelow)
	}
	if n.left {
		column(0, size)
	}
	if n.aboveLeft {
		border[corner] = pix[origin-stride-1]
	}
	if n.above {
		copy(border[corner+1:corner+1+size], pix[origin-stride:])
	}
	if n.aboveRight {
		copy(border[corner+1+size:corner+1+size+countRight], pix[origin-stride+size:])
	}

	if t.pps.ConstrainedIntraPredFlag {
		p.replaceMoving(t, &n, x, y, size, [2]uint{shiftX, shiftY}, countBelow, countRight)
		return
	}
	low, high := corner-2*size, corner+2*size
	if n.belowLeft {
		fillSamples(border[low:corner-size-countBelow], border[corner-size-countBelow])
	}
	if n.aboveRight {
		fillSamples(border[corner+1+size+countRight:high+1], border[corner+size+countRight])
	}
	p.fillMissing(&n, size, P(1)<<uint(t.depth-1))
}

// fillMissing calculates the parts of the border that are not available. Each part has the value of the nearest sample in front of
// it. The parts in front of the first available sample have the value of that sample.
//
// Parameters:
//   - n: the available neighbors.
//   - size: the size of the block.
//   - middle: the value if no sample is available.
func (p *samplePainter[P]) fillMissing(n *neighbors, size int, middle P) {
	if n.belowLeft && n.left && n.aboveLeft && n.above && n.aboveRight {
		return
	}
	border := &p.border
	parts := [5]struct {
		available   bool
		first, last int
	}{
		{n.belowLeft, corner - 2*size, corner - size - 1},
		{n.left, corner - size, corner - 1},
		{n.aboveLeft, corner, corner},
		{n.above, corner + 1, corner + size},
		{n.aboveRight, corner + 1 + size, corner + 2*size},
	}
	value := middle
	for i := range parts {
		if parts[i].available {
			value = border[parts[i].first]
			break
		}
	}
	for i := range parts {
		if part := &parts[i]; part.available {
			value = border[part.last]
		} else {
			fillSamples(border[part.first:part.last+1], value)
		}
	}
}

// replaceMoving calculates the samples that are not available, if the prediction cannot use blocks with motion.
//
// Parameters:
//   - t: the state of the picture.
//   - n: the available neighbors.
//   - x, y: the position in samples of luma.
//   - size: the size of the block in samples of the plane.
//   - shifts: the logarithms of the number of luma samples for one sample of the plane, in the two directions.
//   - countBelow, countRight: the number of samples in the picture, below the block and to its right.
func (p *samplePainter[P]) replaceMoving(t *tree, n *neighbors, x, y, size int, shifts [2]uint, countBelow, countRight int) {
	border := &p.border
	var available [2*corner + 1]bool
	isStill := func(x, y int) bool { return t.picture.motion[y>>2*t.unitColumns+x>>2].lists == 0 }
	for i := range size {
		down, across := i<<shifts[1], i<<shifts[0]
		farDown, farAcross := (size+i)<<shifts[1], (size+i)<<shifts[0]
		available[corner-1-i] = n.left && isStill(x-1, y+down)
		available[corner+1+i] = n.above && isStill(x+across, y-1)
		available[corner-1-size-i] = n.belowLeft && i < countBelow && isStill(x-1, y+farDown)
		available[corner+1+size+i] = n.aboveRight && i < countRight && isStill(x+farAcross, y-1)
	}
	available[corner] = n.aboveLeft && isStill(x-1, y-1)

	low, high := corner-2*size, corner+2*size
	value := P(1) << uint(t.depth-1)
	if first := slices.Index(available[low:high+1], true); first >= 0 {
		value = border[low+first]
	}
	for i := low; i <= high; i++ {
		if available[i] {
			value = border[i]
		} else {
			border[i] = value
		}
	}
}

// fillPlane makes a prediction that changes from one side to the other in both directions.
//
// Parameters:
//   - dst: the block.
//   - b: the adjacent samples.
//   - bits: the logarithm of the size of the block.
func (p *samplePainter[P]) fillPlane(dst area[P], b *border[P], bits uint) {
	size := 1 << bits
	right, below := uint32(b[corner+1+size]), uint32(b[corner-1-size])
	above := b[corner+1:][:size]
	for y := range size {
		row := dst.pix[y*dst.stride:][:size]
		left := uint32(b[corner-1-y])
		n := uint32(size)
		start := n*left + right + uint32(y+1)*below + n
		step := right - left
		down := n - 1 - uint32(y)
		for x := range row {
			row[x] = P((start + uint32(x)*step - left + down*uint32(above[x])) >> (bits + 1))
		}
	}
}

// fillMean makes a prediction with the mean value of the adjacent samples.
//
// Parameters:
//   - dst: the block.
//   - b: the adjacent samples.
//   - bits: the logarithm of the size of the block.
//   - hasEdges: true if the first row and the first column are nearer to the adjacent samples.
func fillMean[P sample](dst area[P], b *border[P], bits uint, hasEdges bool) {
	size := 1 << bits
	sum := uint32(size)
	for i := 1; i <= size; i++ {
		sum += uint32(b[corner-i]) + uint32(b[corner+i])
	}
	mean := sum >> (bits + 1)
	for y := range size {
		fillSamples(dst.pix[y*dst.stride:][:size], P(mean))
	}
	if !hasEdges {
		return
	}
	for i := 1; i < size; i++ {
		dst.pix[i] = P((uint32(b[corner+1+i]) + 3*mean + 2) >> 2)
		dst.pix[i*dst.stride] = P((uint32(b[corner-1-i]) + 3*mean + 2) >> 2)
	}
	dst.pix[0] = P((uint32(b[corner-1]) + 2*mean + uint32(b[corner+1]) + 2) >> 2)
}

// fillDirection makes a prediction that continues the adjacent samples in a direction.
//
// Parameters:
//   - dst: the block.
//   - b: the adjacent samples.
//   - size: the size of the block.
//   - mode: the direction.
//   - hasEdges: true if a prediction along an axis also uses the other side.
//   - depth: the number of bits in a sample.
func (p *samplePainter[P]) fillDirection(dst area[P], b *border[P], size, mode int, hasEdges bool, depth int) {
	isVertical := mode >= 18
	angle := int(angles[mode-2])
	// The line starts at the index of the corner. It has the samples from one side. If the direction goes to the other side, the
	// samples in front of the corner come from there.
	line := &p.line
	reach := size + 1
	if angle > 0 {
		reach = 2*size + 1
	}
	if isVertical {
		copy(line[corner:corner+reach], b[corner:])
	} else {
		for i := range reach {
			line[corner+i] = b[corner-i]
		}
	}
	if angle < 0 {
		inverse := inverseAngles[mode-11]
		for i := int32(size*angle) >> 5; i < 0; i++ {
			other := int((i*inverse + 128) >> 8)
			if !isVertical {
				other = -other
			}
			line[corner+i] = b[corner-other]
		}
	}

	out := dst
	if !isVertical {
		out = area[P]{p.turned[:], 32}
	}
	p.fillLines(out, line, size, angle)
	if angle == 0 && hasEdges {
		// The first column also changes in the same way as the samples at the other side.
		first, middle, most := int32(line[corner+1]), int32(b[corner]), int32(1)<<uint(depth)-1
		for i := range size {
			other := b[corner-1-i]
			if !isVertical {
				other = b[corner+1+i]
			}
			out.pix[i*out.stride] = limit[P](first+(int32(other)-middle)>>1, most)
		}
	}
	if !isVertical {
		turn(dst, out, size)
	}
}

// fillLines makes the rows of a prediction with a direction.
//
// Parameters:
//   - dst: the block.
//   - line: the samples from one side.
//   - size: the size of the block.
//   - angle: the distance that the direction moves for 32 rows.
func (p *samplePainter[P]) fillLines(dst area[P], line *border[P], size, angle int) {
	position := 0
	for y := range size {
		position += angle
		first, part := corner+1+position>>5, uint32(position&31)
		row := dst.pix[y*dst.stride:][:size]
		if part == 0 {
			copy(row, line[first:])
		} else {
			p.kernels.mixLine(row, line[first:first+size+1], part)
		}
	}
}

// mixLine calculates samples between two samples.
//
// Parameters:
//   - dst: the output.
//   - src: the samples. The number of samples is one more than for the output.
//   - part: the distance from the first sample, in units of 1/32.
func mixLine[P sample](dst, src []P, part uint32) {
	before := uint32(src[0])
	for i, v := range src[1:][:len(dst)] {
		after := uint32(v)
		dst[i] = P(((32-part)*before + part*after + 16) >> 5)
		before = after
	}
}

// turn copies a block and exchanges its rows and columns.
//
// Parameters:
//   - dst, src: the blocks.
//   - size: the number of rows.
func turn[P sample](dst, src area[P], size int) {
	for y := range size {
		row := dst.pix[y*dst.stride:][:size]
		for x := range row {
			row[x] = src.pix[x*src.stride+y]
		}
	}
}
