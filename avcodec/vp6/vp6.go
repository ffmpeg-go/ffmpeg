// Header, vectors and filters of VP6
// Copyright (C) 2006 Aurelien Jacobs <aurel@gnuage.org>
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

// Ported to Go from libavcodec/vp6.c and libavcodec/vp6dsp.c in FFmpeg 9.1.

package vp6

import (
	"github.com/avsuite-go/ffmpeg/avcodec/blocks"
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avcodec/vpx"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// These are the filters between the pixels.
const (
	filterTwo      = iota // Two pixels.
	filterFour            // Four pixels, with a factor for each distance and sharpness.
	filterVariable        // One of the two, which depends on the pixels and on the vector.
)

// vp6 implements [version] for VP6.
type vp6 struct {
	subversion  int
	hasFilters  bool // A frame can change the filters.
	filter      int
	leastDetail int32 // The smallest variance for four pixels.
	longest     int   // The largest number in a vector for four pixels.
	sharpness   int
	hasCodes    bool      // The coefficients have Huffman codes.
	second      vpx.Coder // The coder of the coefficients, if they are not in the first part.
	hasSecond   bool
	vectorBits  [2][8]uint8
	order       [64]uint8 // Refer to firstOrder6.
	positions   [64]uint8 // The position of each coefficient in the usual sequence.
	largest     [64]uint8 // The largest position up to each coefficient. Refer to [layer.addBlock].
	runs        [2][14]uint8
	codes
	spare [16 * 16]byte
}

// newVP6 makes the rules of VP6.
func newVP6() version { return &vp6{} }

// combinesEdges implements [version].
func (v *vp6) combinesEdges() bool { return false }

// parts implements [version].
func (v *vp6) parts() int { return 4 }

// startRow implements [version].
func (v *vp6) startRow() {}

// readHeader implements [version].
func (v *vp6) readHeader(l *layer, data []byte, size int) (isNew bool, err error) {
	// at returns a byte, or zero after the end.
	at := func(i int) int {
		if i < len(data) {
			return int(data[i])
		}
		return 0
	}
	first := at(0)
	hasParts := first&1 != 0
	l.isKey = first&0x80 == 0
	l.setQuantizer(first >> 1 & 63)
	second, start, subversion := 0, 1, 0 // second is the start of the second part.
	if l.isKey {
		if subversion = at(1) >> 3; subversion > 8 {
			return false, picture.Unsupported("version")
		}
		v.hasFilters, l.hasFields = at(1)&6 != 0, at(1)&1 != 0
		start = 2
	} else if v.subversion == 0 || l.columns == 0 {
		return false, picture.Invalid("sequence of the frames")
	}
	if hasParts = hasParts || !v.hasFilters; hasParts {
		second = at(start)<<8 | at(start+1)
		start += 2
	}
	if l.isKey {
		if isNew, err = v.readSize(l, at(start), at(start+1)); err != nil {
			return isNew, err
		}
		start += 4 // The two other bytes are the size of the visible part.
	}
	if !setCoder(&l.coder, data, start, size) {
		return isNew, picture.Invalid("start of the coder")
	}
	changesFilter := v.hasFilters
	if c := &l.coder; l.isKey {
		c.Bits(2)
		v.subversion = subversion
		l.changesGolden = false
	} else {
		l.changesGolden = c.Bit(128)
		if v.hasFilters {
			if l.filters = c.Bit(128); l.filters {
				c.Bits(1)
			}
			changesFilter = v.subversion > 7 && c.Bit(128)
		}
	}
	if changesFilter {
		v.readFilter(&l.coder)
	}

	v.hasCodes = l.coder.Bit(128)
	v.hasSecond = hasParts && second != 2 // This is a mark for a stream with one part.
	if !v.hasSecond {
		return isNew, nil
	}
	if v.hasCodes && second <= size {
		v.reader = bitio.NewReader(data[second:size])
		return isNew, nil
	}
	if !setCoder(&v.second, data, second, size) {
		return isNew, picture.Invalid("size of the parts")
	}
	return isNew, nil
}

// setCoder starts a coder. It returns false if there are no data, or if they are not correct.
//
// Parameters:
//   - c: the coder.
//   - data: the data of the packet.
//   - start, end: the part that belongs to the coder.
func setCoder(c *vpx.Coder, data []byte, start, end int) bool {
	if start < 0 || start >= end {
		return false
	}
	coder, isCorrect := vpx.NewCoder(data[start:], end-start)
	*c = coder
	return isCorrect
}

// readSize sets the size of the frames if it is different.
//
// Parameters:
//   - rows, columns: the size in macroblocks.
func (v *vp6) readSize(l *layer, rows, columns int) (isNew bool, err error) {
	if rows == 0 || columns == 0 {
		return false, picture.Invalid("size")
	}
	if columns == l.columns && rows == l.rows {
		return false, nil
	}
	left, below := 0, 0
	switch extra := l.Stream.Extradata; {
	case len(extra) == 0:
		// The container can know that the frames are smaller.
		width, height := l.Stream.Width, l.Stream.Height
		if (width+15)&^15 == 16*columns && (height+15)&^15 == 16*rows {
			left, below = 16*columns-width, 16*rows-height
		}
	case len(extra) == 1:
		left, below = int(extra[0]>>4), int(extra[0]&15)
	}
	return true, l.setSize(columns, rows, left, below)
}

// readFilter decodes the type of the filter between the pixels.
//
// Parameters:
//   - c: the coder.
func (v *vp6) readFilter(c *vpx.Coder) {
	v.filter = filterTwo
	if c.Bit(128) {
		v.filter = filterVariable
		v.leastDetail = int32(c.Bits(5))
		if v.subversion < 8 {
			v.leastDetail <<= 5
		}
		v.longest = 2 << c.Bits(3)
	} else if c.Bit(128) {
		v.filter = filterFour
	}
	v.sharpness = 16
	if v.subversion > 7 {
		v.sharpness = c.Bits(4)
	}
}

// startKey implements [version].
func (v *vp6) startKey(l *layer) {
	l.model.vectorKind, l.model.vectorSign = [2]uint8{162, 164}, [2]uint8{128, 128}
	l.model.vectorSize = firstSizes6
	v.vectorBits, v.runs = firstBits6, firstRuns6
	if v.order = firstOrder6; l.hasFields {
		v.order = firstFieldOrder6
	}
	v.setOrder()
}

// setOrder calculates the sequence of the coefficients.
func (v *vp6) setOrder() {
	next, largest := 1, uint8(0)
	for place := range uint8(16) {
		for position := 1; position < len(v.order); position++ {
			if v.order[position] == place {
				v.positions[next] = uint8(position)
				next++
			}
		}
	}
	for i, position := range v.positions {
		largest = max(largest, position)
		v.largest[i] = largest
		if v.subversion > 6 {
			v.largest[i]++
		}
	}
}

// readVectorModel implements [version].
func (v *vp6) readVectorModel(l *layer) {
	m := &l.model
	for i := range kindChanges6 {
		l.update(&m.vectorKind[i], kindChanges6[i][0])
		l.update(&m.vectorSign[i], kindChanges6[i][1])
	}
	for i := range sizeChanges6 {
		for j, change := range sizeChanges6[i] {
			l.update(&m.vectorSize[i][j], change)
		}
	}
	for i := range bitChanges6 {
		for j, change := range bitChanges6[i] {
			l.update(&v.vectorBits[i][j], change)
		}
	}
}

// readVector implements [version].
func (v *vp6) readVector(l *layer) vector {
	c, m := &l.coder, &l.model
	// read decodes the difference of one of the two numbers.
	read := func(i int) int16 {
		number := 0
		if c.Bit(m.vectorKind[i]) {
			p := &v.vectorBits[i]
			for _, bit := range [...]int{0, 1, 2, 7, 6, 5, 4} {
				number |= c.Number(p[bit]) << bit
			}
			// Bit 3 is always set if the higher bits are zero.
			if number&0xF0 == 0 || c.Bit(p[3]) {
				number |= 8
			}
		} else {
			number = c.Tree(vectorTree, m.vectorSize[i][:])
		}
		if number != 0 && c.Bit(m.vectorSign[i]) {
			number = -number
		}
		return int16(number)
	}
	var near vector
	if l.candidatePosition < 2 {
		near = l.candidates[0]
	}
	near.x += read(0)
	near.y += read(1)
	return near
}

// move implements [version].
func (v *vp6) move(l *layer, m *movement) {
	const spareStride = 16
	parts := v.parts()
	scale := 2 // The filters are for 1/8 pixel.
	if !m.isLuma {
		parts, scale = 2*parts, 1
	}
	x, y := int(m.vector.x)&(parts-1)*scale, int(m.vector.y)&(parts-1)*scale
	usesFour := m.isLuma && v.usesFour(m)

	// The filters continue to the right and down, thus they start at the pixel with the lowest position.
	at := m.first
	if m.second < m.first {
		at = m.second
	}
	taps := func(distance int) *blocks.Taps {
		if usesFour {
			return &filters6[v.sharpness][distance]
		}
		return &twoTaps[distance]
	}
	switch {
	case y == 0:
		blocks.Interpolator.Best(m.dst, m.src[at-1:], m.dstStride, m.stride, 1, 8, 8, taps(x))
	case x == 0:
		blocks.Interpolator.Best(m.dst, m.src[at-m.stride:], m.dstStride, m.stride, m.stride, 8, 8, taps(y))
	default:
		if m.vector.x^m.vector.y < 0 {
			at--
		}
		blocks.Interpolator.Best(v.spare[:], m.src[at-m.stride-1:], spareStride, m.stride, 1, 8, 11, taps(x))
		blocks.Interpolator.Best(m.dst, v.spare[:], m.dstStride, spareStride, spareStride, 8, 8, taps(y))
	}
}

// twoTaps has the filters that use two pixels for each distance, in units of 1/8 pixel. The first one is not in use.
var twoTaps = [8]blocks.Taps{
	{}, {0, 112, 16}, {0, 96, 32}, {0, 80, 48}, {0, 64, 64}, {0, 48, 80}, {0, 32, 96}, {0, 16, 112},
}

// usesFour selects the filter for a block of luma. It returns true for the filter with four pixels.
//
// Parameters:
//   - m: the block.
func (v *vp6) usesFour(m *movement) bool {
	if v.filter != filterVariable {
		return v.filter == filterFour
	}
	x, y := int(m.vector.x), int(m.vector.y)
	if v.longest != 0 && max(x, -x, y, -y) > v.longest {
		return false
	}
	return v.leastDetail == 0 || variance(m.src[m.first:], m.stride) >= v.leastDetail
}

// variance returns the variance of one quarter of the pixels in a block.
//
// Parameters:
//   - src: the pixels.
//   - stride: the distance between two rows.
func variance(src []byte, stride int) int32 {
	sum, squares := int32(0), int32(0)
	for y := 0; y < 8; y += 2 {
		row := src[y*stride:][:8]
		for x := 0; x < 8; x += 2 {
			v := int32(row[x])
			sum += v
			squares += v * v
		}
	}
	return (16*squares - sum*sum) >> 8
}
