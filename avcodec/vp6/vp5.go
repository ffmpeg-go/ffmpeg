// Header and coefficients of VP5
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

// Ported to Go from libavcodec/vp5.c in FFmpeg 9.1.

package vp6

import (
	"github.com/avsuite-go/ffmpeg/avcodec/blocks"
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avcodec/vpx"
)

// unknownContext5 is the context of the coefficients after the last one of a block.
const unknownContext5 = 5

// vp5 implements [version] for VP5.
type vp5 struct {
	vectorLow [2][2]uint8          // The probabilities of the two low bits of a number in a vector.
	tokens    [2][3][3][6][5]uint8 // For luma or chroma, the last kind of token, the group and the context.
	contexts  [4][64]uint8         // The contexts of the coefficients in the last block at each position of the field left.
	ends      [4]uint8             // The number of coefficients in these blocks.
}

// newVP5 makes the rules of VP5.
func newVP5() version { return &vp5{} }

// combinesEdges implements [version].
func (v *vp5) combinesEdges() bool { return true }

// parts implements [version].
func (v *vp5) parts() int { return 2 }

// readHeader implements [version].
func (v *vp5) readHeader(l *layer, data []byte, size int) (isNew bool, err error) {
	coder, isCorrect := vpx.NewCoder(data, size)
	if !isCorrect {
		return false, picture.Invalid("start of the coder")
	}
	l.coder = coder
	c := &l.coder
	l.filters = true
	l.isKey = !c.Bit(128)
	c.Bits(1)
	l.setQuantizer(c.Bits(6))
	if !l.isKey {
		if l.columns == 0 {
			return false, picture.Invalid("sequence of the frames")
		}
		return false, nil
	}
	c.Bits(8)
	if c.Bits(5) > 5 {
		return false, picture.Unsupported("version")
	}
	c.Bits(2)
	l.hasFields = c.Bits(1) != 0
	rows, columns := c.Bits(8), c.Bits(8)
	visibleRows, visibleColumns := c.Bits(8), c.Bits(8)
	if visibleRows == 0 || visibleRows > rows || visibleColumns == 0 || visibleColumns > columns {
		return false, picture.Invalid("size")
	}
	c.Bits(2)
	if columns == l.columns && rows == l.rows {
		return false, nil
	}
	return true, l.setSize(columns, rows, 0, 0)
}

// startKey implements [version].
func (v *vp5) startKey(l *layer) {
	l.model.vectorKind, l.model.vectorSign = [2]uint8{128, 128}, [2]uint8{128, 128}
	for i := range v.vectorLow {
		v.vectorLow[i] = [2]uint8{85, 128}
		for j := range l.model.vectorSize[i] {
			l.model.vectorSize[i][j] = 128
		}
	}
}

// readVectorModel implements [version].
func (v *vp5) readVectorModel(l *layer) {
	for i := range vectorChanges5 {
		changes := &vectorChanges5[i]
		l.update(&l.model.vectorKind[i], changes[0])
		l.update(&l.model.vectorSign[i], changes[1])
		l.update(&v.vectorLow[i][0], changes[2])
		l.update(&v.vectorLow[i][1], changes[3])
	}
	for i := range vectorChanges5 {
		for j := range l.model.vectorSize[i] {
			l.update(&l.model.vectorSize[i][j], vectorChanges5[i][4+j])
		}
	}
}

// readVector implements [version].
func (v *vp5) readVector(l *layer) vector {
	c := &l.coder
	// read decodes one of the two numbers.
	read := func(i int) int16 {
		if !c.Bit(l.model.vectorKind[i]) {
			return 0
		}
		isNegative := c.Bit(l.model.vectorSign[i])
		low := c.Number(v.vectorLow[i][0])
		low |= c.Number(v.vectorLow[i][1]) << 1
		number := int16(low | c.Tree(vectorTree, l.model.vectorSize[i][:])<<2)
		if isNegative {
			return -number
		}
		return number
	}
	x := read(0)
	return vector{x, read(1)}
}

// readTokenModel implements [version].
func (v *vp5) readTokenModel(l *layer) error {
	latest := [11]uint8{128, 128, 128, 128, 128, 128, 128, 128, 128, 128, 128}
	for plane := range firstChanges5 {
		l.updateTokens(&latest, &l.model.first[plane], &firstChanges5[plane])
	}
	l.updateOthers(&latest, &otherChanges5)
	for plane := range l.model.first {
		for node, lines := range firstLines5 {
			for context, line := range lines {
				l.model.firstTokens[plane][context][node] = onLine(l.model.first[plane][node], line, 254)
			}
		}
		for kind := range otherLines5 {
			for group := range otherLines5[kind] {
				for node, lines := range otherLines5[kind][group] {
					for context, line := range lines {
						v.tokens[plane][kind][group][context][node] = onLine(l.model.others[plane][kind][group][node], line, 254)
					}
				}
			}
		}
	}
	return nil
}

// startRow implements [version].
func (v *vp5) startRow() {
	v.contexts = [4][64]uint8{}
	v.ends = [4]uint8{24, 24, 24, 24}
}

// readTokens implements [version].
func (v *vp5) readTokens(l *layer, x int) error {
	if l.coder.IsExhausted() {
		return picture.Invalid("end of the coefficients")
	}
	for i := range l.coefficients {
		above := &l.above[l.position(i, x)]
		contexts, end := &v.contexts[leftOf(i)], &v.ends[leftOf(i)]
		context := 6*contexts[0] + above.context
		count := v.readBlock(l, &l.coefficients[i], contexts, i>>2, context)
		for j := count; j <= min(int(*end), 24) && j < 64 && count < min(int(*end), 24); j++ {
			contexts[j] = unknownContext5
		}
		*end = uint8(count)
		above.context = contexts[0]
		l.largest[i] = 63
	}
	return nil
}

// readBlock decodes the coefficients of a block. It returns the number of positions before the end.
//
// Parameters:
//   - b: gets the coefficients.
//   - contexts: the contexts from the last block. It gets those of the current block.
//   - plane: 0 for luma, and 1 for chroma.
//   - context: the context of the first coefficient.
func (v *vp5) readBlock(l *layer, b *blocks.Block, contexts *[64]uint8, plane int, context uint8) int {
	c := &l.coder
	others := &l.model.first[plane]
	tokens := &l.model.firstTokens[plane][context]
	kind := tokenOne
	factor := int32(1)
	for i := 0; ; {
		if c.Bit(tokens[0]) {
			size, context := readSize(c, tokens, others)
			contexts[i], kind = context, min(int(context), tokenLarge)
			isNegative := c.Bit(128)
			if context == 4 {
				size = readMore(c, size) // The sign of a large number is before these bits.
			}
			if isNegative {
				size = -size
			}
			b[blocks.Zigzag[i]] = int16(size * factor)
		} else {
			// There is no end immediately after a zero.
			if kind != tokenZero && !c.Bit(tokens[1]) {
				return i
			}
			contexts[i], kind = 0, tokenZero
		}
		if i++; i == len(b) {
			return i
		}
		group := groups5[i]
		others = &l.model.others[plane][kind][group]
		if tokens = (*[5]uint8)(others[:]); group < 3 {
			tokens = &v.tokens[plane][kind][group][contexts[i]]
		}
		factor = l.otherFactor
	}
}

// move implements [version].
func (v *vp5) move(_ *layer, m *movement) {
	blocks.AverageNoRound(m.dst, m.dstStride, m.src[m.first:], m.stride, m.src[m.second:], m.stride)
}
