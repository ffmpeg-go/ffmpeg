// Vectors and types of macroblocks in VP5 and VP6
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

// vector is a movement. The units are different for luma and chroma, and in the two formats. Refer to [version].
type vector struct{ x, y int16 }

// typeWeights has the weights of the types. The indexes are the number of candidates for the vector, the type, and if the type is
// different from that of the previous macroblock.
type typeWeights [3][types][2]uint8

// model has the probabilities that the two formats have in common.
type model struct {
	weights     typeWeights
	types       [3][types][10]uint8 // For the same type, and then for typeTree. The second index is the previous type.
	vectorKind  [2]uint8            // For a horizontal or a vertical number.
	vectorSign  [2]uint8            // They have the same index.
	vectorSize  [2][7]uint8         // For vectorTree.
	first       [2][11]uint8        // For the first coefficients of luma and chroma. Refer to readValue.
	others      [2][3][6][11]uint8  // For the others. The indexes are luma or chroma, the last kind of token, and the group.
	firstTokens [2][36][5]uint8     // They depend on the context.
}

// readTypeModel decodes the changes of the weights, and calculates the probabilities of the types.
func (l *layer) readTypeModel() {
	c := &l.coder
	for context := range l.model.weights {
		if c.Bit(174) {
			l.model.weights[context] = presetWeights[c.Bits(4)][context]
		}
		if !c.Bit(254) {
			continue
		}
		for kind := range l.model.weights[context] {
			for i := range l.model.weights[context][kind] {
				if !c.Bit(205) {
					continue
				}
				isNegative := c.Bit(128)
				change := c.Tree(changeTree, changeModel[:])
				if change == 0 {
					change = 4 * c.Bits(7)
				}
				if isNegative {
					change = -change
				}
				l.model.weights[context][kind][i] += uint8(change)
			}
		}
	}

	// share returns a probability from the weights of the two branches of a node.
	share := func(zero, one int) uint8 { return uint8(1 + 255*zero/(1+zero+one)) }
	for context, weights := range l.model.weights {
		for last := range weights {
			var w [types]int
			for kind := range w {
				if kind != last { // There is a different probability for the same type.
					w[kind] = 100 * int(weights[kind][1])
				}
			}
			same, other := int(weights[last][0]), int(weights[last][1])
			still, near := w[typeStill]+w[typeDelta], w[typeFirst]+w[typeSecond]
			special, goldenStill := w[typeInside]+w[typeFour], w[typeGoldenStill]+w[typeGoldenDelta]
			goldenNear := w[typeGoldenFirst] + w[typeGoldenSecond]
			l.model.types[context][last] = [10]uint8{
				uint8(255 - 255*same/(1+same+other)),
				share(still+near, special+goldenStill+goldenNear),
				share(still, near),
				share(special, goldenStill+goldenNear),
				share(w[typeStill], w[typeDelta]),
				share(w[typeFirst], w[typeSecond]),
				share(w[typeInside], w[typeFour]),
				share(goldenStill, goldenNear),
				share(w[typeGoldenStill], w[typeGoldenDelta]),
				share(w[typeGoldenFirst], w[typeGoldenSecond]),
			}
		}
	}
}

// findCandidates finds the vectors of the adjacent macroblocks. It returns the context for the type: 0 for two different vectors,
// 1 for none, and 2 for one.
//
// Parameters:
//   - x, y: the position of the macroblock.
//   - reference: the vectors must have this reference.
func (l *layer) findCandidates(x, y int, reference int8) int {
	l.candidates = [2]vector{}
	count := 0
	for i, n := range nearBlocks {
		column, row := x+int(n.x), y+int(n.y)
		if column < 0 || column >= l.columns || row < 0 {
			continue
		}
		m := &l.macroblocks[row*l.columns+column]
		if typeReferences[m.kind] != reference || m.vector == l.candidates[0] || m.vector == (vector{}) {
			continue
		}
		l.candidates[count] = m.vector
		if count++; count == 2 {
			return 0
		}
		l.candidatePosition = i
	}
	return count + 1
}

// readVectors decodes the type and the vectors of a macroblock.
//
// Parameters:
//   - x, y: the position of the macroblock.
func (l *layer) readVectors(x, y int) {
	context := l.findCandidates(x, y, previous)
	p := &l.model.types[context][l.kind]
	kind := l.kind
	if !l.coder.Bit(p[0]) {
		kind = uint8(l.coder.Tree(typeTree, p[1:]))
	}
	if typeReferences[kind] == golden && kind != typeGoldenStill {
		l.findCandidates(x, y, golden)
	}
	v := vector{}
	switch kind {
	case typeFirst, typeGoldenFirst:
		v = l.candidates[0]
	case typeSecond, typeGoldenSecond:
		v = l.candidates[1]
	case typeDelta, typeGoldenDelta:
		v = l.version.readVector(l)
	case typeFour:
		l.readFour(x, y)
		return
	}
	l.setVector(x, y, kind, v)
}

// setVector sets the type of a macroblock, and one vector for all its blocks.
//
// Parameters:
//   - x, y: the position of the macroblock.
//   - kind: the type.
//   - v: the vector.
func (l *layer) setVector(x, y int, kind uint8, v vector) {
	l.kind = kind
	l.macroblocks[y*l.columns+x] = macroblock{kind, v}
	for i := range l.vectors {
		l.vectors[i] = v
	}
}

// readFour decodes a vector for each block of luma.
//
// Parameters:
//   - x, y: the position of the macroblock.
func (l *layer) readFour(x, y int) {
	l.kind = typeFour
	var kinds [4]int
	for i := range kinds {
		kinds[i] = l.coder.Bits(2)
	}
	var sum vector
	for i, kind := range kinds {
		v := vector{}
		switch kind {
		case 1:
			v = l.version.readVector(l)
		case 2:
			v = l.candidates[0]
		case 3:
			v = l.candidates[1]
		}
		l.vectors[i] = v
		sum.x += v.x
		sum.y += v.y
	}
	l.macroblocks[y*l.columns+x] = macroblock{typeFour, l.vectors[3]}

	// quarter divides a number by 4. It rounds a half away from zero.
	quarter := func(v int16) int16 {
		if v > 0 {
			return int16((int(v) + 2) >> 2)
		}
		return int16((int(v) + 1) >> 2)
	}
	l.vectors[4] = vector{quarter(sum.x), quarter(sum.y)}
	l.vectors[5] = l.vectors[4]
}
