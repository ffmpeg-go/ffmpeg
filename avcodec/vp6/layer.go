// Macroblocks of VP5 and VP6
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

// Ported to Go from libavcodec/vp56.c in FFmpeg 9.1.

package vp6

import (
	"github.com/avsuite-go/ffmpeg/avcodec/blocks"
	"github.com/avsuite-go/ffmpeg/avcodec/vpx"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// version has the parts that are different in the two formats. It can keep data for a layer.
type version interface {
	// readHeader reads the header of a frame and prepares the coders. The first size bytes of the data belong to the layer. The
	// result is true if the frames have a new size, also if there is an error after that.
	readHeader(l *layer, data []byte, size int) (isNew bool, err error)
	// startKey sets the parts of the model that a key frame starts again.
	startKey(l *layer)
	// readVectorModel decodes the changes of the probabilities for the vectors.
	readVectorModel(l *layer)
	// readTokenModel decodes the changes of the probabilities for the coefficients.
	readTokenModel(l *layer) error
	// startRow prepares the contexts for a row of macroblocks.
	startRow()
	// readVector decodes a vector that is not equal to a vector near it.
	readVector(l *layer) vector
	// readTokens decodes the coefficients of the macroblock in column x.
	readTokens(l *layer, x int) error
	// combinesEdges is true if the prediction of the first coefficient also uses the blocks at the upper corners.
	combinesEdges() bool
	// parts returns the number of positions in one pixel of luma.
	parts() int
	// move makes a block from pixels between those of a reference.
	move(l *layer, m *movement)
}

// These are the types of a macroblock.
const (
	typeStill = iota // The vector is zero.
	typeInside
	typeDelta
	typeFirst  // The vector is that of the first adjacent macroblock.
	typeSecond // The vector is that of the second one.
	typeGoldenStill
	typeGoldenDelta
	typeFour // Each block of luma has a vector.
	typeGoldenFirst
	typeGoldenSecond
	types
)

// These are the references of a macroblock.
const (
	noReference = -1 + iota
	inside
	previous
	golden
	references
)

// typeReferences has the reference of each type.
var typeReferences = [types]int8{
	typeStill: previous, typeInside: inside, typeDelta: previous, typeFirst: previous, typeSecond: previous, typeGoldenStill: golden,
	typeGoldenDelta: golden, typeFour: previous, typeGoldenFirst: golden, typeGoldenSecond: golden,
}

// macroblock has the properties that other macroblocks use.
type macroblock struct {
	kind   uint8
	vector vector
}

// firstCoefficient has the first coefficient of a block, which predicts that of the adjacent blocks.
type firstCoefficient struct {
	reference int8
	context   uint8 // The context for the coefficients of the adjacent blocks.
	value     int16
}

// layer decodes the colors or the alpha channel.
type layer struct {
	*decoder
	version version
	isAlpha bool
	coder   vpx.Coder

	isKey         bool
	hasFields     bool // A macroblock can have the rows of the fields in different blocks.
	changesGolden bool
	filters       bool // Filter the edges of the blocks in the reference.
	limit         int32
	firstFactor   int16
	otherFactor   int32

	model             model
	macroblocks       []macroblock
	above             []firstCoefficient // For the blocks above the current row. Refer to position.
	left              [4]firstCoefficient
	last              [3][references]int16 // The last first coefficient of each plane.
	hasCompleteFrame  bool
	fieldProbability  int
	isField           bool // The current macroblock has a field in each pair of blocks.
	kind              uint8
	vectors           [6]vector // For each block of the macroblock.
	candidates        [2]vector
	candidatePosition int // The index of the last candidate in nearBlocks. It stays the same if there is no candidate.
	coefficients      [6]blocks.Block
	largest           [6]uint8 // The position of the last coefficient. Refer to addBlock.
	references        [references]*avutil.Frame
	spare             [16 * 32]byte
}

// newLayer makes a layer.
//
// Parameters:
//   - d: the decoder.
//   - v: the rules of the format.
//   - isAlpha: the layer has the alpha channel.
func newLayer(d *decoder, v version, isAlpha bool) *layer {
	return &layer{decoder: d, version: v, isAlpha: isAlpha}
}

// resize prepares the layer for a new size.
func (l *layer) resize() {
	l.hasCompleteFrame = false
	l.macroblocks = make([]macroblock, l.columns*l.rows)
	l.above = make([]firstCoefficient, 4*l.columns+6)
}

// keep changes the references of the next frame.
//
// Parameters:
//   - f: the current frame, or nil.
//   - isGolden: the frame also replaces the golden frame.
func (l *layer) keep(f *avutil.Frame, isGolden bool) {
	for i := previous; i <= golden; i++ {
		if i == golden && !isGolden {
			continue
		}
		if old := l.references[i]; old != nil {
			old.Release()
		}
		if l.references[i] = nil; f != nil {
			l.references[i] = f.Share()
		}
	}
}

// setQuantizer selects the factors of the coefficients.
//
// Parameters:
//   - index: the index in the tables.
func (l *layer) setQuantizer(index int) {
	l.limit = int32(filterLimits[index])
	l.firstFactor, l.otherFactor = int16(firstFactors[index])<<2, int32(otherFactors[index])<<2
}

// planeOf returns the plane of a block.
//
// Parameters:
//   - block: the number of the block.
func (l *layer) planeOf(block int) int {
	if l.isAlpha {
		return 3
	}
	return max(block-3, 0)
}

// leftOf returns the index in the field left for a block.
//
// Parameters:
//   - block: the number of the block.
func leftOf(block int) int { return block>>1 + block>>2&block }

// position returns the index in the field above for a block. There is an unused element at each side of a plane.
//
// Parameters:
//   - block: the number of the block.
//   - column: the number of the macroblock in the row.
func (l *layer) position(block, column int) int {
	switch block {
	case 4:
		return 2*l.columns + 3 + column
	case 5:
		return 3*l.columns + 5 + column
	}
	return 1 + 2*column + block&1
}

// decode makes the pixels of a frame. It returns false if the frame has an error, and there is no frame to repair it.
//
// Parameters:
//   - f: gets the pixels.
func (l *layer) decode(f *avutil.Frame) bool {
	l.references[inside] = f
	if l.isKey {
		l.model.weights = firstWeights
		l.version.startKey(l)
		for i := range l.macroblocks {
			l.macroblocks[i].kind = typeInside
		}
	} else {
		l.readTypeModel()
		l.version.readVectorModel(l)
		l.kind = typeStill
	}
	isCorrect := l.version.readTokenModel(l) != nil || l.decodeRows()
	l.references[inside] = nil
	if isCorrect {
		l.keep(f, l.isKey || l.changesGolden)
	}
	return isCorrect
}

// decodeRows makes the pixels after the header. Refer to decode for the result.
func (l *layer) decodeRows() bool {
	l.isField = false
	if l.hasFields {
		l.fieldProbability = l.coder.Bits(8)
	}
	l.last = [3][references]int16{1: {inside: 128}, 2: {inside: 128}}
	for i := range l.above {
		l.above[i] = firstCoefficient{reference: noReference}
	}
	l.above[2*l.columns+2].reference, l.above[3*l.columns+4].reference = inside, inside

	isDamaged := false
	for y := range l.rows {
		for i := range l.left {
			l.left[i] = firstCoefficient{reference: noReference}
		}
		l.version.startRow()
		for x := range l.columns {
			if !isDamaged {
				if isDamaged = l.readMacroblock(x, y) != nil; isDamaged {
					l.coefficients = [6]blocks.Block{} // A part of them can be correct, but FFmpeg shows it as noise.
					if !l.hasCompleteFrame {
						return false
					}
				}
			}
			if isDamaged {
				// The damaged macroblocks are those of the previous frame.
				if l.kind = typeInside; !l.isKey {
					l.setVector(x, y, typeStill, vector{})
				}
			}
			l.paint(x, y)
		}
	}
	if !isDamaged {
		l.hasCompleteFrame = true
	}
	return true
}

// readMacroblock decodes the type, the vectors and the coefficients of a macroblock.
//
// Parameters:
//   - x, y: the position of the macroblock.
func (l *layer) readMacroblock(x, y int) error {
	if l.hasFields {
		p := l.fieldProbability
		if x > 0 && l.isField {
			p -= p >> 1
		} else if x > 0 {
			p += (256 - p) >> 1
		}
		l.isField = l.coder.Bit(uint8(p))
	}
	if l.isKey {
		l.kind = typeInside
	} else {
		l.readVectors(x, y)
	}
	return l.version.readTokens(l, x)
}

// predictFirst adds the predictions to the first coefficients of a macroblock, and multiplies the results by their factor.
//
// Parameters:
//   - x: the number of the column.
func (l *layer) predictFirst(x int) {
	reference := typeReferences[l.kind]
	for i := range l.coefficients {
		at, left := l.position(i, x), &l.left[leftOf(i)]
		above := &l.above[at]
		sum, count := 0, 0
		add := func(c *firstCoefficient) {
			if c.reference == reference {
				sum += int(c.value)
				count++
			}
		}
		add(left)
		add(above)
		if l.version.combinesEdges() {
			if count < 2 {
				add(&l.above[at-1])
			}
			if count < 2 {
				add(&l.above[at+1])
			}
		}
		last := &l.last[max(i-3, 0)][reference]
		switch count {
		case 0:
			sum = int(*last)
		case 2:
			sum /= 2
		}
		value := l.coefficients[i][0] + int16(sum)
		*last = value
		above.value, above.reference = value, reference
		left.value, left.reference = value, reference
		l.coefficients[i][0] = value * l.firstFactor
	}
}

// update decodes a flag, and a new probability if the flag is true.
//
// Parameters:
//   - p: gets the probability.
//   - change: the probability of the flag.
func (l *layer) update(p *uint8, change uint8) bool {
	if !l.coder.Bit(change) {
		return false
	}
	*p = uint8(max(l.coder.Bits(7)<<1, 1))
	return true
}

// updateTokens decodes the changes of the probabilities for the coefficients. In a key frame, a probability without a change is
// equal to the last one that changed.
//
// Parameters:
//   - latest: the last probability for each token.
//   - model: gets the probabilities.
//   - changes: the probabilities of the changes.
func (l *layer) updateTokens(latest, model, changes *[11]uint8) {
	for i := range model {
		if l.update(&model[i], changes[i]) {
			latest[i] = model[i]
		} else if l.isKey {
			model[i] = latest[i]
		}
	}
}

// updateOthers is updateTokens for all coefficients after the first one.
//
// Parameters:
//   - latest: refer to updateTokens.
//   - changes: the probabilities of the changes. The indexes are the last kind of token, luma or chroma, and the group.
func (l *layer) updateOthers(latest *[11]uint8, changes *[3][2][6][11]uint8) {
	for kind := range changes {
		for plane := range changes[kind] {
			for group := range changes[kind][plane] {
				l.updateTokens(latest, &l.model.others[plane][kind][group], &changes[kind][plane][group])
			}
		}
	}
}

// onLine calculates a probability for a context from that for all contexts.
//
// Parameters:
//   - p: the probability for all contexts.
//   - line: the factor and the offset.
//   - most: the largest result.
func onLine(p uint8, line [2]int16, most int) uint8 {
	return uint8(min(max((int(p)*int(line[0])+128)>>8+int(line[1]), 1), most))
}

// These are the kinds of a token. They are also the contexts of the next one.
const (
	tokenZero = iota
	tokenOne
	tokenLarge
)

// readSize decodes the size of a coefficient that is not zero. It also returns the context that VP5 uses for the next block: 1 for
// the size 1, 2 for the size 2, 3 for the sizes 3 and 4, and 4 for the others.
//
// Parameters:
//   - c: the coder.
//   - tokens: the probabilities of the most frequent sizes.
//   - others: the probabilities of the other sizes.
func readSize(c *vpx.Coder, tokens *[5]uint8, others *[11]uint8) (size int32, context uint8) {
	switch {
	case !c.Bit(tokens[2]):
		return 1, 1
	case c.Bit(tokens[3]):
		return int32(c.Tree(largeTree, others[6:])), 4
	case c.Bit(tokens[4]):
		return 3 + int32(c.Number(others[5])), 3
	}
	return 2, 2
}

// readMore decodes the additional bits of a large coefficient, and returns its size.
//
// Parameters:
//   - c: the coder.
//   - index: the index in largeNumbers.
func readMore(c *vpx.Coder, index int32) int32 {
	number, bits := &largeNumbers[index], int32(0)
	for _, p := range number.bits {
		bits = bits<<1 | int32(c.Number(p))
	}
	return number.base + bits
}
