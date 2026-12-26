// Modes and vectors of VP7 and VP8 macroblocks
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

import "github.com/avsuite-go/ffmpeg/avcodec/vpx"

// vector is the distance between a block and its prediction in a different frame, in units of 1/4 pixel of luma.
type vector struct{ x, y int16 }

// macroblock has the properties of 16x16 pixels.
type macroblock struct {
	mode       uint8
	chromaMode uint8
	reference  uint8 // The index of the frame that predicts the pixels, or current.
	segment    uint8
	split      uint8 // The index in splits.
	skip       bool  // There are no coefficients.
	vector     vector
	vectors    [16]vector // For each part. Without parts, only the first one is valid.
	smallModes [16]uint8
}

// setVector sets one vector for all pixels.
//
// Parameters:
//   - mode: the mode.
//   - v: the vector.
func (m *macroblock) setVector(mode uint8, v vector) {
	m.mode, m.split, m.vector, m.vectors[0] = mode, splitNone, v, v
}

// at returns the vector of a small block.
//
// Parameters:
//   - i: the number of the block.
func (m *macroblock) at(i int) vector { return m.vectors[splits[m.split].parts[i]] }

// readModes decodes the modes of a row. It returns the number of macroblocks before the end of the data.
//
// Parameters:
//   - y: the number of the row.
func (d *decoder) readModes(y int) int {
	d.leftModes = [4]uint8{smallMean, smallMean, smallMean, smallMean}
	line := d.row(y)
	for x := range line {
		if d.coder.IsExhausted() {
			return x
		}
		d.readMacroblock(&line[x], x, y)
	}
	return d.columns
}

// readMacroblock decodes the modes of a macroblock.
//
// Parameters:
//   - m: the macroblock.
//   - x, y: its position.
func (d *decoder) readMacroblock(m *macroblock, x, y int) {
	c, model := &d.coder, &d.model
	d.version.readSegment(d, x, y, m)
	m.skip = d.canSkip && c.Bit(model.skip)

	if d.isKey {
		m.reference = current
		m.mode = uint8(c.Tree(keyModeTree, keyModeModel[:]))
		above := d.aboveModes[4*x:][:4]
		if m.mode == modeSmall {
			for i := range m.smallModes {
				mode := uint8(c.Tree(smallModeTree, keySmallModel[above[i&3]][d.leftModes[i>>2]][:]))
				m.smallModes[i], above[i&3], d.leftModes[i>>2] = mode, mode, mode
			}
		} else {
			mode := d.rules.keySmallModes[m.mode]
			for i := range above {
				above[i], d.leftModes[i] = mode, mode
			}
		}
		m.chromaMode = uint8(c.Tree(chromaModeTree, keyChromaModel[:]))
		return
	}

	if c.Bit(model.inter) {
		m.reference = previous
		if c.Bit(model.other) {
			m.reference = d.version.readOther(d)
		}
		d.version.readVector(d, x, y, m)
		return
	}
	m.reference, m.split, m.vectors[0] = current, splitNone, vector{}
	m.mode = uint8(c.Tree(modeTree, model.modes[:]))
	if m.mode == modeSmall {
		for i := range m.smallModes {
			m.smallModes[i] = uint8(c.Tree(smallModeTree, smallModel[:]))
		}
	}
	m.chromaMode = uint8(c.Tree(chromaModeTree, model.chroma[:]))
}

// readParted decodes the parts of a macroblock and their vectors.
//
// Parameters:
//   - v: the rules of the format.
//   - above, left: the adjacent macroblocks.
//   - m: the macroblock.
//   - best: the prediction of the vectors.
func (d *decoder) readParted(v version, above, left, m *macroblock, best vector) {
	c := &d.coder
	m.mode, m.split = modeSplit, splitSmall
	if c.Bit(splitModel[0]) {
		m.split = splitQuarters
		if c.Bit(splitModel[1]) {
			m.split = splitRows + uint8(c.Number(splitModel[2]))
		}
	}
	for i, block := range splits[m.split].first {
		var toLeft, over vector
		if block&3 == 0 {
			toLeft = left.at(int(block) + 3)
		} else {
			toLeft = m.at(int(block) - 1)
		}
		if block < 4 {
			over = above.at(int(block) + 12)
		} else {
			over = m.at(int(block) - 4)
		}
		p := v.partModel(toLeft, over)
		result := &m.vectors[i]
		switch {
		case !c.Bit(p[0]):
			*result = toLeft
		case !c.Bit(p[1]):
			*result = over
		case !c.Bit(p[2]):
			*result = vector{}
		default:
			*result = d.readChange(best)
		}
		m.vector = *result
	}
}

// readChange decodes the difference between a vector and its prediction. It returns the vector.
//
// Parameters:
//   - v: the prediction.
func (d *decoder) readChange(v vector) vector {
	v.y += int16(readComponent(&d.coder, &d.model.vectors[0], d.rules.vectorBits))
	v.x += int16(readComponent(&d.coder, &d.model.vectors[1], d.rules.vectorBits))
	return v
}

// readComponent decodes a component of the difference between two vectors.
//
// Parameters:
//   - c: the coder.
//   - p: the probabilities: one for a large value, one for the sign, seven for small values, and one for each bit of a large
//     value.
//   - bits: the number of bits in a large value.
func readComponent(c *vpx.Coder, p *[19]uint8, bits int) (v int) {
	const large = 9
	if c.Bit(p[0]) {
		for i := range 3 {
			v += c.Number(p[large+i]) << i
		}
		for i := bits - 1; i > 3; i-- {
			v += c.Number(p[large+i]) << i
		}
		// A value less than 16 always has the bit for 8, because it is large.
		if v < 16 || c.Bit(p[large+3]) {
			v += 8
		}
	} else {
		v = 4 * c.Number(p[2])
		v += 2 * c.Number(p[3+3*v>>2])
		v += c.Number(p[4+3*(v>>2)+v>>1&1])
	}
	if v != 0 && c.Bit(p[1]) {
		return -v
	}
	return v
}
