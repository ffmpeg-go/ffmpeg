// Rules of VP8
// Copyright (C) 2010 David Conrad
// Copyright (C) 2010 Ronald S. Bultje
// Copyright (C) 2010 Fiona Glaser
// Copyright (C) 2012 Daniel Kang
// Copyright (C) 2014 Peter Ross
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

// Ported to Go from libavcodec/vp8.c in FFmpeg 9.1.

package vp8

import (
	"encoding/binary"

	"github.com/avsuite-go/ffmpeg/avcodec/picture"
)

// vp8 is the [version] for VP8.
type vp8 struct{}

// rules implements [version].
func (vp8) rules() rules {
	return rules{
		above: 127, left: 129, vectorBits: 10,
		keySmallModes: [modeSmall]uint8{smallMean, smallHorizontal, smallVertical, smallGradient},
		transforms:    &transforms8,
	}
}

// readHeader implements [version].
func (vp8) readHeader(d *decoder, data []byte) error {
	if len(data) < 3 {
		return picture.Invalid("size of the packet")
	}
	h := &d.header
	h.isKey, h.profile, h.isHidden = data[0]&1 == 0, data[0]>>1&7, data[0]&0x10 == 0
	size := little24(data) >> 5
	data = data[3:]
	h.mover = mover{filters: &sixTaps, isWhole: h.profile == 3}
	if h.profile != 0 {
		h.mover.filters = &twoTaps
	}

	width, height := d.Stream.Width, d.Stream.Height
	start := 0
	if h.isKey {
		start = 7
	}
	if size > len(data)-start {
		return picture.Invalid("size of the header")
	}
	if h.isKey {
		if little24(data) != 0x2A019D {
			return picture.Invalid("start code")
		}
		// FFmpeg ignores the scale, which is in the two highest bits.
		width = int(binary.LittleEndian.Uint16(data[3:]) & 0x3FFF)
		height = int(binary.LittleEndian.Uint16(data[5:]) & 0x3FFF)
		d.startKey(&firstVectorModel8)
	}
	data, err := d.setCoder(data[start:], size)
	if err != nil {
		return err
	}

	c := &d.coder
	if h.isKey {
		h.hasOtherColors, h.isFullRange = c.Bit(128), c.Bit(128)
	}
	h.hasSegments = false
	if h.isSegmented = c.Bit(128); h.isSegmented {
		d.readSegments()
	}
	h.isSimple, h.level, h.sharpness = c.Bit(128), c.Bits(6), c.Bits(3)
	if h.hasChanges = c.Bit(128); h.hasChanges && c.Bit(128) {
		for _, list := range [][]int{h.frameChange[:], h.modeChange[modeSmall:]} {
			for i := range list {
				if c.Bit(128) {
					if list[i] = c.Bits(6); c.Bit(128) {
						list[i] = -list[i]
					}
				}
			}
		}
	}
	if err := d.readParts(data, 1<<c.Bits(2)); err != nil {
		return err
	}
	if err := d.resize(width, height); err != nil {
		return err
	}
	d.readQuantizers()

	if !h.isKey {
		// readSource returns the frame that replaces a reference.
		readSource := func(isCurrent bool, other int) int {
			if isCurrent {
				return current
			}
			switch c.Bits(2) {
			case 1:
				return previous
			case 2:
				return other
			}
			return noFrame
		}
		changesGolden, changesAlternate := c.Bit(128), c.Bit(128)
		h.newGolden = readSource(changesGolden, alternate)
		h.newAlternate = readSource(changesAlternate, golden)
		h.isOpposite[golden], h.isOpposite[alternate] = c.Bit(128), c.Bit(128)
	}
	if h.keepsModel = c.Bit(128); !h.keepsModel {
		d.savedModel = d.model
	}
	h.replacesPrevious = h.isKey || c.Bit(128)
	d.readTokenModel()
	if h.canSkip = c.Bit(128); h.canSkip {
		d.model.skip = uint8(c.Bits(8))
	}
	if !h.isKey {
		d.model.inter, d.model.other, d.model.golden = uint8(c.Bits(8)), uint8(c.Bits(8)), uint8(c.Bits(8))
		d.readModel(19)
	}
	return nil
}

// readSegments decodes the properties of the segments.
func (d *decoder) readSegments() {
	c, h := &d.coder, &d.header
	h.hasSegments = c.Bit(128)
	if c.Bit(128) {
		h.isAbsolute = c.Bit(128)
		for i := range h.segmentFactor {
			h.segmentFactor[i] = readSigned(c, 7)
		}
		for i := range h.segmentLevel {
			h.segmentLevel[i] = readSigned(c, 6)
		}
	}
	if h.hasSegments {
		for i := range d.model.segments {
			d.model.segments[i] = uint8(readOr(c, 8, 255))
		}
	}
}

// readParts prepares the coders for the coefficients.
//
// Parameters:
//   - data: the data after the modes. It starts with the sizes of the parts without the last one.
//   - count: the number of parts.
func (d *decoder) readParts(data []byte, count int) error {
	d.parts = d.parts[:0]
	sizes := data
	if data = data[min(3*(count-1), len(data)):]; len(sizes) < 3*(count-1) {
		return picture.Invalid("number of parts")
	}
	for i := range count - 1 {
		size := little24(sizes[3*i:])
		if err := d.addPart(data, size); err != nil {
			return err
		}
		data = data[size:]
	}
	return d.addPart(data, len(data))
}

// readQuantizers decodes the factors of the coefficients.
func (d *decoder) readQuantizers() {
	c, h := &d.coder, &d.header
	base := c.Bits(7)
	var changes [5]int // For the first coefficient of luma, the two kinds of coefficients of the mean values, and those of chroma.
	for i := range changes {
		changes[i] = readSigned(c, 4)
	}
	for i := range h.quantizers {
		index := base
		if h.isSegmented {
			index = h.segmentFactor[i]
			if !h.isAbsolute {
				index += base
			}
		}
		first := func(change int) int32 { return int32(firstFactors8[min(max(index+change, 0), 127)]) }
		other := func(change int) int32 { return int32(otherFactors8[min(max(index+change, 0), 127)]) }
		h.quantizers[i] = quantizer{
			luma:   [2]int32{first(changes[0]), other(0)},
			means:  [2]int32{2 * first(changes[1]), max(other(changes[2])*101581>>16, 8)}, // The second factor is 155/100.
			chroma: [2]int32{min(first(changes[3]), 132), other(changes[4])},
		}
	}
}

// readSegment implements [version].
func (vp8) readSegment(d *decoder, x, y int, m *macroblock) {
	at := y*d.columns + x
	switch {
	case d.hasSegments:
		p := &d.model.segments
		if d.coder.Bit(p[0]) {
			m.segment = 2 + uint8(d.coder.Number(p[2]))
		} else {
			m.segment = uint8(d.coder.Number(p[1]))
		}
	case d.isSegmented && d.lastSegments != nil:
		m.segment = d.lastSegments[at]
	default:
		m.segment = 0
	}
	d.segments[at] = m.segment
}

// partModel implements [version].
func (vp8) partModel(left, above vector) *[3]uint8 {
	zero := vector{}
	i := 0
	switch {
	case left == above && left == zero:
		i = 4
	case left == above:
		i = 3
	case above == zero:
		i = 2
	case left == zero:
		i = 1
	}
	return &partModels8[i]
}

// readVector implements [version].
func (v vp8) readVector(d *decoder, x, y int, m *macroblock) {
	const zero, nearest, near, split = 0, 1, 2, 3
	at := d.index(x, y)
	above := at - d.columns - 1
	neighbors := [3]*macroblock{&d.macroblocks[above], &d.macroblocks[at-1], &d.macroblocks[above-1]}
	var vectors [4]vector // The different vectors of the neighbors.
	var weights [4]uint8
	last := 0
	for i, n := range neighbors {
		if n.reference == current {
			continue
		}
		weight := uint8(2 - i>>1)
		w := n.vector
		if w == (vector{}) {
			weights[zero] += weight
			continue
		}
		if d.isOpposite[m.reference] != d.isOpposite[n.reference] {
			w = vector{-w.x, -w.y}
		}
		if last == 0 || w != vectors[last] {
			last++
			vectors[last] = w
		}
		weights[last] += weight
	}

	c := &d.coder
	if !c.Bit(modeContexts8[weights[zero]][0]) {
		m.setVector(modeStill, vector{})
		return
	}
	if weights[split] > 0 && vectors[1] == vectors[3] {
		weights[nearest]++
	}
	if weights[near] > weights[nearest] {
		weights[near], weights[nearest] = weights[nearest], weights[near]
		vectors[near], vectors[nearest] = vectors[nearest], vectors[near]
	}
	if !c.Bit(modeContexts8[weights[nearest]][1]) {
		m.setVector(modeVector, d.limit(vectors[nearest], x, y))
		return
	}
	if !c.Bit(modeContexts8[weights[near]][2]) {
		m.setVector(modeVector, d.limit(vectors[near], x, y))
		return
	}
	best := vector{}
	if weights[nearest] >= weights[zero] {
		best = vectors[nearest]
	}
	best = d.limit(best, x, y)
	divided := uint8(0)
	for i, n := range neighbors {
		if n.mode == modeSplit {
			divided += uint8(2 - i>>1)
		}
	}
	if c.Bit(modeContexts8[divided][3]) {
		d.readParted(v, neighbors[0], neighbors[1], m, best)
		return
	}
	m.setVector(modeVector, d.readChange(best))
}

// limit moves a vector into the permitted range, which is one macroblock around the frame.
//
// Parameters:
//   - v: the vector.
//   - x, y: the position of the macroblock.
func (d *decoder) limit(v vector, x, y int) vector {
	one := func(v int16, position, count int) int16 {
		least, most := -64*(position+1), 64*(count-position)
		return int16(min(max(int(v), max(least, -1<<15)), min(most, 1<<15-1)))
	}
	return vector{one(v.x, x, d.columns), one(v.y, y, d.rows)}
}

// readOther implements [version].
func (vp8) readOther(d *decoder) uint8 { return golden + uint8(d.coder.Number(d.model.golden)) }
