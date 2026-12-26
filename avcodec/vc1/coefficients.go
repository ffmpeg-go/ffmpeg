// Coefficients of VC-1 blocks
// Copyright (c) 2011 Mashiat Sarker Shakkhar
// Copyright (c) 2006-2007 Konstantin Shishkov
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

// Ported to Go from libavcodec/vc1_block.c in FFmpeg 9.1.

package vc1

import (
	"github.com/avsuite-go/ffmpeg/avcodec/blocks"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// coefficientReader reads coefficients.
type coefficientReader struct {
	bitio.Reader

	// These are the lengths of the fields for a coefficient without a code. A slice has them before its first such coefficient. The
	// length zero means that the slice had no such coefficient before now.
	levelBits, runBits int
	hasFineLevels      bool // The levels can have more bits, because the quantizer is small or can change.
}

// coefficient is a coefficient and its position.
type coefficient struct {
	run    int // The number of zeros before it.
	value  int
	isLast bool // The remaining coefficients of the block are zero.
}

// read reads a coefficient. It returns false if the data is damaged.
//
// Parameters:
//   - t: the codes.
func (r *coefficientReader) read(t *coefficientTable) (c coefficient, ok bool) {
	symbol := r.VLC(t.vlc)
	if symbol < 0 {
		return c, false
	}
	if symbol == t.escape {
		return r.readEscape(t)
	}
	e := t.events[symbol]
	c = coefficient{int(e.run), int(e.level), int(symbol) >= t.last || r.Left() < 0}
	return r.withSign(c), true
}

// withSign reads the sign of a coefficient.
//
// Parameters:
//   - c: the coefficient.
func (r *coefficientReader) withSign(c coefficient) coefficient {
	if r.Flag() {
		c.value = -c.value
	}
	return c
}

// readEscape reads a coefficient without a code of its own. It returns false if the data is damaged.
//
// Parameters:
//   - t: the codes.
func (r *coefficientReader) readEscape(t *coefficientTable) (c coefficient, ok bool) {
	hasLongLevel := r.Flag()
	if !hasLongLevel && !r.Flag() {
		return r.readExplicit(), true
	}
	symbol := r.VLC(t.vlc)
	if symbol < 0 || symbol >= t.escape {
		return c, false
	}
	e, part := t.events[symbol], 0
	c = coefficient{run: int(e.run), value: int(e.level), isLast: int(symbol) >= t.last}
	if c.isLast {
		part = 1
	}
	if hasLongLevel {
		c.value += int(t.mostLevel[part][e.run])
	} else {
		c.run += int(t.mostRun[part][e.level]) + 1
	}
	return r.withSign(c), true
}

// readExplicit reads a coefficient that has its run and its level as numbers.
func (r *coefficientReader) readExplicit() (c coefficient) {
	c.isLast = r.Flag()
	if r.levelBits == 0 {
		if !r.hasFineLevels {
			r.levelBits = readUnary(&r.Reader, 1, 6) + 2
		} else if r.levelBits = int(r.Bits(3)); r.levelBits == 0 {
			r.levelBits = int(r.Bits(2)) + 8
		}
		r.runBits = 3 + int(r.Bits(2))
	}
	c.run = int(r.Bits(r.runBits))
	isNegative := r.Flag()
	c.value = int(r.Bits(r.levelBits))
	if isNegative {
		c.value = -c.value
	}
	return c
}

// quantizerOf has the factors that change the coefficients in the bitstream into the ones for the transform.
type quantizerOf struct {
	scale int
	step  int // The absolute value becomes larger by this number. It is zero for a uniform quantizer.
}

// apply returns the coefficient for the transform.
//
// Parameters:
//   - value: the number in the bitstream.
func (q quantizerOf) apply(value int) int16 {
	v := int(int16(value * q.scale))
	if v < 0 {
		return int16(v - q.step)
	}
	return int16(v + q.step)
}

// These are the shapes of the transforms, without the information about the halves that have coefficients.
const (
	shape8x8 = iota
	shape8x4
	shape4x8
	shape4x4
	shapeCount
)

// shape is a shape of the transforms in a block of 8 by 8 pixels.
type shape struct {
	split        split // The value of split if all parts can have coefficients.
	starts       []int // The index of the first coefficient of each part.
	columns      []int // The position of each part.
	rows         []int
	quarters     []uint32 // For each part, bits for the quarters of the block that it includes.
	coefficients int      // The number of coefficients in each part.
}

// shapes has the properties for each index of a shape.
var shapes = [shapeCount]shape{
	{split8x8, []int{0}, []int{0}, []int{0}, []uint32{0xF}, 64},
	{split8x4, []int{0, 32}, []int{0, 0}, []int{0, 4}, []uint32{0xC, 0x3}, 32},
	{split4x8, []int{0, 4}, []int{0, 4}, []int{0, 0}, []uint32{0xA, 0x5}, 32},
	{split4x4, []int{0, 4, 32, 36}, []int{0, 4, 0, 4}, []int{0, 0, 4, 4}, []uint32{8, 4, 2, 1}, 16},
}

// shapeOf returns the index of the shape, and the parts that have coefficients. The first part is the highest bit.
//
// Parameters:
//   - s: the value of split.
func shapeOf(s split) (index int, parts uint32) {
	switch s {
	case split8x4Top:
		return shape8x4, 2
	case split8x4Bottom:
		return shape8x4, 1
	case split8x4:
		return shape8x4, 3
	case split4x8Left:
		return shape4x8, 2
	case split4x8Right:
		return shape4x8, 1
	case split4x8:
		return shape4x8, 3
	case split4x4:
		return shape4x4, 0xF
	}
	return shape8x8, 1
}

// residue has the information about the differences to the prediction of a macroblock.
type residue struct {
	quarters uint32 // Four bits for each block, for the quarters with coefficients.
	splits   uint32 // Four bits for each block, for the shape of the transforms.
	intra    uint8  // One bit for each block with intra prediction.

	split      split
	isForBlock bool // Each block has a code for its shape.
	isForAll   bool // The code of the macroblock is for all its blocks.
	isNotFirst bool // There was a block with coefficients.
}

// newResidue returns the state before the first block. It reads the shape for the macroblock if the header does not tell the
// shape.
//
// Parameters:
//   - hasCoefficients: false if no block of the macroblock has coefficients.
func (d *decoder) newResidue(hasCoefficients bool) residue {
	s := residue{split: d.split}
	if !d.hasOneSplit && hasCoefficients {
		const forAll = 8
		code := max(d.r.VLC(d.codes.macroblockSplit[d.splitTable]), 0)
		s.split, s.isForAll = split(code&7), code&forAll != 0
	}
	return s
}

// addDifference reads the coefficients of a block without intra prediction, and adds the transformed block to the prediction. It
// returns false if the data is damaged.
//
// Parameters:
//   - n: the index of the block in the macroblock.
//   - s: the state of the transforms.
//   - quantizer: the quantizer. It is negative for a quantizer without a half step.
//   - dst, stride: the prediction.
func (d *decoder) addDifference(n int, s *residue, quantizer int, dst []byte, stride int) bool {
	r := &d.r
	shape, parts := d.readShape(s)
	layout, order := &shapes[shape], d.interOrders[shape]
	q := d.quantizerOf(quantizer)
	b, quarters := &d.difference, uint32(0)
	*b = blocks.Block{}
	for part, start := range layout.starts {
		if parts>>(len(layout.starts)-1-part)&1 == 0 {
			continue
		}
		quarters |= layout.quarters[part]
		at := 0
		for isLast := false; !isLast; at++ {
			c, ok := r.read(d.interTable)
			if !ok {
				return false
			}
			if at += c.run; at >= layout.coefficients {
				break
			}
			b[start+int(order[at])] = q.apply(c.value)
			isLast = c.isLast
		}
		add := d.transforms.add[shape]
		if at == 1 {
			add = d.transforms.addMean[shape]
		}
		add(dst[layout.columns[part]+layout.rows[part]*stride:], stride, b[start:])
	}
	s.quarters |= quarters << (n * 4)
	s.splits |= uint32(layout.split) << (n * 4)
	return true
}

// readShape reads the shape of the transforms of a block, and which parts have coefficients.
//
// Parameters:
//   - s: the state of the transforms.
func (d *decoder) readShape(s *residue) (index int, parts uint32) {
	r := &d.r
	kind := s.split
	if s.isForBlock {
		kind = blockSplits[d.splitTable][max(r.VLC(d.codes.blockSplit[d.splitTable]), 0)]
	}
	index, parts = shapeOf(kind)
	switch {
	case index == shape4x4:
		parts = uint32(r.VLC(d.codes.smallPattern[d.splitTable])+1) & 0xF
	case index != shape8x8 && (d.hasOneSplit || s.isForAll && !s.isForBlock && s.isNotFirst || !d.isNewRuntime && s.isNotFirst):
		// The bits have the two parts in the opposite order.
		if absent := readTernary(&r.Reader); absent != 0 {
			parts = uint32(absent)
		} else {
			parts = 3
		}
	}
	if !d.hasOneSplit && !s.isForAll {
		s.isForBlock = true
	}
	s.isNotFirst = true
	return index, parts
}

// quantizerOf returns the factors for a quantizer.
//
// Parameters:
//   - quantizer: the quantizer. It is negative for a quantizer without a half step.
func (d *decoder) quantizerOf(quantizer int) quantizerOf {
	step := max(quantizer, -quantizer)
	q := quantizerOf{scale: step * 2}
	if quantizer > 0 && d.hasHalfStep {
		q.scale++
	}
	if !d.isUniform {
		q.step = step
	}
	return q
}
