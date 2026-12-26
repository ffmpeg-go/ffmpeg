// Selection of the motion and the type of each macroblock
// Copyright (c) 2000, 2001 Fabrice Bellard
// Copyright (c) 2002-2004 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libavcodec/motion_est.c in FFmpeg 9.1.

package mpegenc

import (
	"encoding/binary"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/blocks"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// candidates is a set of types for a macroblock. The encoder selects one of them.
type candidates uint16

// These are the bits of [candidates]. The names with "Fields" are the types with a vector for each field.
const (
	candidateIntra candidates = 1 << iota
	candidateInter
	candidateInter4   // One vector for each block.
	candidateSkipped  // The vector zero.
	candidateDirect   // The vectors depend on the next picture.
	candidateForward  // From the previous picture.
	candidateBackward // From the next picture.
	candidateBoth     // The average of both pictures.
	candidateInterFields
	candidateForwardFields
	candidateBackwardFields
	candidateBothFields
	candidateDirectZero // The direct mode without a correction.
)

// fieldVectors has the vectors for the fields of the macroblocks. The first index is the field of the macroblock, and the
// second index is the field of the reference picture.
type fieldVectors [2][2][]vector

// motionTables has the vectors that the search finds for each macroblock.
type motionTables struct {
	inter                     []vector
	forward, backward         []vector
	bothForward, bothBackward []vector
	direct                    []vector
	interFields               fieldVectors
	bFields                   [2]fieldVectors // Forward and backward.
	interSelect               [2][]uint8      // The best field of the reference picture for each field.
	bSelect                   [2][2][]uint8
}

// newMotionTables makes the tables.
//
// Parameters:
//   - size: the number of elements in each table.
//   - hasB, hasFields: true if the encoder needs the tables for B-pictures and for fields.
func newMotionTables(size int, hasB, hasFields bool) (t motionTables) {
	t.inter = make([]vector, size)
	makeFields := func(vectors *fieldVectors, selections *[2][]uint8) {
		for i := range 2 {
			selections[i] = make([]uint8, size)
			for j := range 2 {
				vectors[i][j] = make([]vector, size)
			}
		}
	}
	if hasFields {
		makeFields(&t.interFields, &t.interSelect)
	}
	if !hasB {
		return t
	}
	for _, table := range []*[]vector{&t.forward, &t.backward, &t.bothForward, &t.bothBackward, &t.direct} {
		*table = make([]vector, size)
	}
	if hasFields {
		makeFields(&t.bFields[0], &t.bSelect[0])
		makeFields(&t.bFields[1], &t.bSelect[1])
	}
	return t
}

// penaltyFactor returns the cost of one bit in the scores of a method.
//
// Parameters:
//   - method: the method.
func (s *slice) penaltyFactor(method comparison) int {
	switch method.method() {
	case compareDCT:
		return 3 * s.lambda >> (lambdaShift + 1)
	case compareSATD:
		return 2 * s.lambda >> lambdaShift
	case compareRate, comparePSNR, compareSSE, compareNSSE:
		return s.lambda2 >> lambdaShift
	case compareBits, compareMedianSAD:
		return 1
	}
	return s.lambda >> lambdaShift
}

// setPenalties calculates the cost of a bit for each step of the search.
func (s *slice) setPenalties() {
	p := &s.motion.penalty
	p.full, p.sub, p.final = s.penaltyFactor(s.options.compareFull), s.penaltyFactor(s.options.compareSub), s.penaltyFactor(s.options.compareFinal)
}

// setWindows moves the windows to the current macroblock.
//
// Parameters:
//   - backward: true to also set the window for the next picture.
func (s *slice) setWindows(backward bool) {
	m := &s.motion
	at := func(planes *[3]plane) (w window) {
		for i := range planes {
			w.planes[i] = planes[i].pixels
			shiftX, shiftY := uint(0), uint(0)
			if i > 0 {
				shiftX, shiftY = 1, 1
			}
			w.at[i] = planes[i].origin + (16*s.mbY>>shiftY)*planes[i].stride + 16*s.mbX>>shiftX
		}
		return w
	}
	m.source[0], m.target[0] = at(&s.current.source), at(&s.previous.planes)
	if backward {
		m.target[2] = at(&s.next.planes)
	}
}

// setLimits calculates the area in which the block can move. The unit is a full pixel.
func (s *slice) setLimits() {
	m := &s.motion
	corner := point{16 * s.mbX, 16 * s.mbY}
	low, high := corner.scale(-1), point{16*s.mbWidth - 16, 16*s.mbHeight - 16}.sub(corner)
	switch {
	case s.unrestricted:
		low, high = point{-16, -16}.sub(corner), point{s.width, s.height}.sub(corner)
	case s.family == familyH261:
		low, high = low.clip(point{-15, -15}, point{}), high.clip(point{}, point{15, 15})
	}
	largest := maxVector >> s.vectorShift
	distance := s.options.searchRange >> s.vectorShift
	if distance == 0 || distance > largest {
		distance = largest
	}
	m.limits.low = point{max(low.x, -distance), max(low.y, -distance)}
	m.limits.high = point{min(high.x, distance), min(high.y, distance)}
}

// readNeighbors reads the vectors to the left and above. The rows go down.
//
// Parameters:
//   - table: the vectors.
//   - i: the index of the macroblock or the block.
//   - stride: the distance between two rows.
//   - right: the distance from the block above to the block above and right.
//   - shift: the number of bits for the parts of a pixel in the limits.
func (s *slice) readNeighbors(table []vector, i, stride, right int, shift uint) (n predictors) {
	low, high := s.motion.limits.low, s.motion.limits.high
	n.left = table[i-1].point()
	n.left.x = min(n.left.x, high.x<<shift)
	if s.firstLine {
		return n
	}
	n.top, n.topRight = table[i-stride].point(), table[i-stride+right].point()
	n.top.y = min(n.top.y, high.y<<shift)
	n.topRight = point{max(n.topRight.x, low.x<<shift), min(n.topRight.y, high.y<<shift)}
	n.median = medianPoint(n.left, n.top, n.topRight)
	return n
}

// estimateInter finds the vectors and the types for a macroblock of a P-picture.
func (s *slice) estimateInter() {
	m, xy := &s.motion, s.xy
	s.setWindows(false)
	s.setPenalties()
	m.costs = &s.vectorCosts[s.searchCodes[0]]
	s.setLimits()
	m.still = false

	block, stride := m.source[0].pixels(0, 0), m.stride[0]
	sum := addPixels16.Best(block, stride)
	variance := s.measureVariance(block, sum)

	p := s.newProbe(blocks.Size16, 16, 0, 0)
	if s.options.method != methodZero {
		n := s.readNeighbors(s.current.vectors, s.blocks[0], s.blockStride, 2, s.vectorShift)
		m.predicted = n.left
		if !s.firstLine && s.family == familyH263 {
			m.predicted = n.median
		}
		p.search(&n, s.vectors.inter, 1<<16>>s.vectorShift)
	}
	difference := sse16.Best(block, m.target[0].pixels(0, p.best.x+p.best.y*stride), stride, 16)
	s.differences[xy] = uint16((difference + 128) >> 8)
	m.differenceSum += (difference + 128) >> 8
	interScore := min(difference, variance-500+s.lambda2>>lambdaShift*100)
	m.sceneChange += squareRoot(uint32(interScore)) - squareRoot(uint32(variance-500+s.lambda2>>lambdaShift*20))

	// The search for four vectors and for fields is only useful if the picture has details.
	useBlocks := s.options.flags.Has(avcodec.FlagFourVectors) && !m.still && variance > 50<<8 && difference > 10<<8
	useFields := s.options.flags.Has(avcodec.FlagFieldMotion) && !m.still
	if s.options.decision != decideSimple {
		s.candidates[xy] = s.listInter(&p, variance, difference, useBlocks, useFields)
		return
	}

	p.finish()
	if s.options.compareSub != s.options.compareFinal && !m.still {
		p.score = p.measureFinal(p.best)
	}
	kind, score := candidateInter, p.score
	if useBlocks {
		if blocks := s.searchBlocks(p.best); blocks < score {
			kind, score = candidateInter4, blocks
		}
	}
	if useFields {
		if fields := s.searchFields(0, &s.vectors.interFields, &s.vectors.interSelect, p.best); fields < score {
			kind, score = candidateInterFields, fields
		}
	}
	s.setInterVector(p.best, kind != candidateInter4)
	if s.scoreIntra(block, sum, variance) < score {
		kind = candidateIntra
	}
	s.current.isIntra[xy] = kind == candidateIntra
	s.candidates[xy] = kind
}

// measureVariance calculates the variance and the mean value of a macroblock, and adds the variance to the sum.
//
// Parameters:
//   - block: the pixels.
//   - sum: the sum of the pixels.
func (s *slice) measureVariance(block []byte, sum int) int {
	variance := square16.Best(block, s.motion.stride[0]) - int(uint32(sum)*uint32(sum)>>8) + 500
	s.means[s.xy] = uint8((sum + 128) >> 8)
	s.variances[s.xy] = uint16((variance + 128) >> 8)
	s.motion.varianceSum += (variance + 128) >> 8
	return variance
}

// scoreIntra estimates the score of an intra macroblock.
//
// Parameters:
//   - block: the pixels.
//   - sum: the sum of the pixels.
//   - variance: refer to [slice.measureVariance].
func (s *slice) scoreIntra(block []byte, sum, variance int) int {
	score, stride := variance-500, s.stride
	if s.options.compareFinal.method() != compareSSE {
		row := uint64((sum+128)>>8) * 0x0101010101010101 // Eight pixels with the mean value.
		for y := range 16 {
			pixels := s.motion.scratch[y*stride:][:16]
			binary.LittleEndian.PutUint64(pixels, row)
			binary.LittleEndian.PutUint64(pixels[8:], row)
		}
		score = s.compareFinal.functions[blocks.Size16](s, s.motion.scratch, block, stride, 16)
	}
	return score + s.motion.penalty.final*16 + s.options.intraPenalty
}

// listInter finds all types that the encoder must try for a macroblock of a P-picture.
//
// Parameters:
//   - p: the result of the search in full pixels.
//   - variance, difference: the noise of the macroblock before and after the motion.
//   - useBlocks, useFields: true to search for the vectors of blocks and fields.
func (s *slice) listInter(p *probe, variance, difference int, useBlocks, useFields bool) (kinds candidates) {
	if difference*2+200*256 > variance && s.options.intraPenalty == 0 {
		kinds |= candidateIntra
	}
	if variance*2+200*256 > difference || s.qscale > 24 {
		kinds |= candidateInter
		p.finish()
		if s.options.has(flagMoveZero) && p.best != (point{}) {
			kinds |= candidateSkipped
		}
	} else {
		p.best = p.best.scale(1 << s.vectorShift)
	}
	if useBlocks && s.searchBlocks(p.best) < noScore {
		kinds |= candidateInter4
	}
	s.setInterVector(p.best, !useBlocks)
	if useFields && s.searchFields(0, &s.vectors.interFields, &s.vectors.interSelect, p.best) < noScore {
		kinds |= candidateInterFields
	}
	return kinds
}

// setInterVector writes the vector of a macroblock to the tables.
//
// Parameters:
//   - v: the vector.
//   - all: true to also write it for the four blocks.
func (s *slice) setInterVector(v point, all bool) {
	s.vectors.inter[s.xy] = v.vector()
	if all {
		s.setBlockVectors(v.vector())
	}
}

// setBlockVectors writes one vector for the four blocks of a macroblock.
//
// Parameters:
//   - v: the vector.
func (s *slice) setBlockVectors(v vector) {
	for _, i := range s.blocks[:4] {
		s.current.vectors[i] = v
	}
}

// searchBlocks finds a vector for each of the four blocks.
//
// Parameters:
//   - v: the vector of the macroblock.
//
// It returns the score of the macroblock, or noScore if all vectors are the same.
func (s *slice) searchBlocks(v point) int {
	m, shift, stride := &s.motion, s.vectorShift, s.motion.stride[0]
	for i := 1; i < 4; i++ {
		offset := 8*(i&1) + 8*(i>>1)*stride
		m.source[i], m.target[i] = m.source[0].move(offset), m.target[0].move(offset)
	}
	limited := s.unrestricted && s.width&15 != 0 && s.height&15 != 0
	total, sum, same := 0, point{}, true
	measureAgain := s.compareSub.method.method() != s.compareFinal.method.method()
	for i := range 4 {
		if limited {
			m.limits.high = point{s.width - 16*s.mbX - 8*(i&1), s.height - 16*s.mbY - 8*(i>>1)}
		}
		n := s.readBlockNeighbors(i)
		n.previous = v
		if limited {
			high := point{m.limits.high.x << shift, m.limits.high.y << shift}
			for _, p := range [5]*point{&n.left, &n.top, &n.topRight, &n.median, &n.previous} {
				*p = point{min(p.x, high.x), min(p.y, high.y)}
			}
		}
		predicted := m.predicted
		p := s.newProbe(blocks.Size8, 8, i, i)
		p.searchPart(&n, s.vectors.inter, 1<<16>>shift)
		p.finish()
		if measureAgain {
			mask := 1<<shift - 1
			full := p.best.shift(shift)
			s.moveBlock(m.pixelMode, m.scratch[8*(i&1)+8*(i>>1)*stride:], m.target[i].pixels(0, full.x+full.y*stride), stride, blocks.Size8, 8,
				point{p.best.x & mask, p.best.y & mask})
			m.predicted = predicted
			total += m.cost(p.best, m.penalty.final)
		} else {
			total += p.score
		}
		if s.quarter {
			sum = sum.add(p.best.halve())
		} else {
			sum = sum.add(p.best)
		}
		s.current.vectors[s.blocks[i]] = p.best.vector()
		same = same && p.best == v
	}
	if same {
		return noScore
	}
	if measureAgain {
		total += s.compareFinal.functions[blocks.Size16](s, m.source[0].pixels(0, 0), m.scratch, stride, 16)
	}
	if s.compareFinal.chroma {
		chroma := point{roundChroma(sum.x), roundChroma(sum.y)}
		full, stride := chroma.shift(1), m.stride[1]
		for i := range 2 {
			blocks.HalfPels[m.pixelMode][blocks.Size8][chroma.x&1+chroma.y&1*2].Best(m.scratch[8*i:], m.target[0].pixels(1+i, full.x+full.y*stride), stride, 8)
		}
		for i := range 2 {
			total += s.compareFinal.functions[blocks.Size8](s, m.source[0].pixels(1+i, 0), m.scratch[8*i:], stride, 8)
		}
	}
	m.predicted = v
	return s.addTypeCost(total)
}

// addTypeCost adds the approximate cost of the type of a macroblock with several vectors.
//
// Parameters:
//   - score: the score of the pixels and the vectors.
func (s *slice) addTypeCost(score int) int {
	if s.compareFinal.method.method() == compareRate {
		return score
	}
	return score + 11*s.motion.penalty.final
}

// readBlockNeighbors reads the vectors of the neighbors of a block, and sets the predicted vector.
//
// Parameters:
//   - i: the number of the block in the macroblock.
func (s *slice) readBlockNeighbors(i int) (n predictors) {
	low, high, shift := s.motion.limits.low, s.motion.limits.high, s.vectorShift
	table, at := s.current.vectors, s.blocks[i]
	n.left = table[at-1].point()
	n.left.x = min(n.left.x, high.x<<shift)
	if s.firstLine && i < 2 {
		s.motion.predicted = n.left
		return n
	}
	above := at - s.blockStride
	n.top, n.topRight = table[above].point(), table[above+rightNeighbors[i]].point()
	n.top.y = min(n.top.y, high.y<<shift)
	n.topRight = point{min(max(n.topRight.x, low.x<<shift), high.x<<shift), min(n.topRight.y, high.y<<shift)}
	n.median = medianPoint(n.left, n.top, n.topRight)
	s.motion.predicted = n.median
	return n
}

// rightNeighbors has the distance from the block above to the third neighbor of each block in a macroblock.
var rightNeighbors = [4]int{2, 1, 1, -1}

// roundChroma changes the sum of the vectors of four blocks to a vector for the chroma.
//
// Parameters:
//   - v: one coordinate of the sum.
func roundChroma(v int) int {
	return [16]int{0, 0, 0, 1, 1, 1, 1, 1, 0, 0, 0, 0, 0, 0, 1, 1}[v&15] + v>>3
}

// searchFields finds a vector for each field of a macroblock.
//
// Parameters:
//   - target: the index of the window for the reference picture.
//   - tables, selections: get the vectors and the best fields. Refer to [motionTables].
//   - v: the vector of the macroblock.
//
// It returns the score of the macroblock, or noScore if the fields move as the macroblock does.
func (s *slice) searchFields(target int, tables *fieldVectors, selections *[2][]uint8, v point) int {
	m, xy := &s.motion, s.xy
	m.source[1] = m.source[0].moveAll(m.stride[0], m.stride[1])
	m.target[target+1] = m.target[target].moveAll(m.stride[0], m.stride[1])
	m.limits.low.y >>= 1
	m.limits.high.y >>= 1
	for i := range m.stride {
		m.stride[i] *= 2
	}
	stride := m.stride[0]
	total, same := 0, true
	for field := range 2 {
		best, bestField := noScore, 0
		for reference := range 2 {
			table := tables[field][reference]
			n := s.readNeighbors(table, xy, s.mbStride, 1, 1) // FFmpeg also uses one bit for quarter pixels.
			if !s.firstLine {
				n.topRight.x = min(n.topRight.x, m.limits.high.x<<1)
				n.median = medianPoint(n.left, n.top, n.topRight)
			}
			m.predicted = n.left
			n.previous = point{v.x, v.y / 2}
			p := s.newProbe(blocks.Size16, 8, field, target+reference)
			p.searchPart(&n, table, 1<<15)
			p.finish()
			table[xy] = p.best.vector()
			score := p.score + m.penalty.final
			if s.compareSub.method.method() != s.compareFinal.method.method() {
				full := p.best.shift(1)
				blocks.HalfPels[m.pixelMode][blocks.Size16][p.best.x&1+p.best.y&1*2].Best(m.scratch, m.target[target+reference].pixels(0, full.x+full.y*stride), stride, 8)
				score = s.compareFinal.functions[blocks.Size16](s, m.source[field].pixels(0, 0), m.scratch, stride, 8)
				score += m.cost(p.best, m.penalty.final) + m.penalty.final
			}
			if field != reference {
				score++ // The same field is a little better.
			}
			if score < best {
				best, bestField = score, reference
			}
		}
		result := tables[field][bestField][xy].point()
		same = same && result.x == v.x && result.y&1 == 0 && result.y*2 == v.y && bestField == field
		selections[field][xy] = uint8(bestField)
		total += best
	}
	m.limits.low.y *= 2
	m.limits.high.y *= 2
	for i := range m.stride {
		m.stride[i] /= 2
	}
	if same {
		return noScore
	}
	return s.addTypeCost(total)
}

// estimateFirst finds a vector for a macroblock before the usual search. This search starts at the end of the picture.
func (s *slice) estimateFirst() {
	m, xy, shift, table := &s.motion, s.xy, s.vectorShift, s.vectors.inter
	s.setWindows(false)
	m.penalty.pre = s.penaltyFactor(s.options.comparePre)
	m.costs = &s.vectorCosts[s.searchCodes[0]]
	s.setLimits()
	m.still = false

	low, high := m.limits.low, m.limits.high
	var n predictors
	n.left = table[xy+1].point()
	n.left.x = max(n.left.x, low.x<<shift)
	m.predicted = n.left
	if !s.firstLine {
		n.top, n.topRight = table[xy+s.mbStride].point(), table[xy+s.mbStride-1].point()
		n.top.y = max(n.top.y, low.y<<shift)
		n.topRight = point{min(n.topRight.x, high.x<<shift), max(n.topRight.y, low.y<<shift)}
		n.median = medianPoint(n.left, n.top, n.topRight)
		m.predicted = n.median
	}
	p := s.newProbe(blocks.Size16, 16, 0, 0)
	p.search(&n, table, 1<<16>>shift)
	table[xy] = p.best.scale(1 << shift).vector()
}

// estimateDirection finds the vector of a macroblock from one picture.
//
// Parameters:
//   - table: gets the vector.
//   - target: the index of the window for the picture.
//   - code: the code for the range of the vectors.
//   - scale: the length of the vectors compared with a P-picture. Refer to [scaleVector].
//
// It returns the score.
func (s *slice) estimateDirection(table []vector, target, code, scale int) int {
	m := &s.motion
	m.still = false
	m.costs = &s.vectorCosts[code]
	s.setLimits()
	p := s.newProbe(blocks.Size16, 16, 0, target)
	if s.options.method != methodZero {
		n := s.readNeighbors(table, s.xy, s.mbStride, 1, s.vectorShift)
		m.predicted = n.left
		p.search(&n, s.vectors.inter, scale)
	}
	p.finish()
	if s.options.compareSub != s.options.compareFinal && !m.still {
		p.score = p.measureFinal(p.best)
	}
	table[s.xy] = p.best.vector()
	return p.score
}

// vectorPair has the two vectors of a macroblock that is the average of two pictures.
type vectorPair struct{ forward, backward point }

// add returns the sum of two pairs.
func (v vectorPair) add(w vectorPair) vectorPair {
	return vectorPair{v.forward.add(w.forward), v.backward.add(w.backward)}
}

// negative returns the opposite vectors.
func (v vectorPair) negative() vectorPair {
	return vectorPair{v.forward.scale(-1), v.backward.scale(-1)}
}

// hash returns a number for the map of positions. Different pairs can have the same number.
func (v vectorPair) hash() int {
	return v.forward.x + 17*v.forward.y + 63*v.backward.x + 117*v.backward.y
}

// measurePair measures the average of two pictures.
//
// Parameters:
//   - v: the vectors.
//   - predicted: the vectors of the macroblock to the left.
func (s *slice) measurePair(v, predicted vectorPair) int {
	m, stride, mask := &s.motion, s.motion.stride[0], 1<<s.vectorShift-1
	for i, vector := range [2]point{v.forward, v.backward} {
		mode := blocks.Put
		if i == 1 {
			mode = blocks.Average
		}
		full := vector.shift(s.vectorShift)
		s.moveBlock(mode, m.scratch, m.target[2*i].pixels(0, full.x+full.y*stride), stride, blocks.Size16, 16, point{vector.x & mask, vector.y & mask})
	}
	cost := func(costs *[2*maxDistance + 1]uint8, d point) int {
		return (int(costs[d.x+maxDistance]) + int(costs[d.y+maxDistance])) * m.penalty.final
	}
	return cost(&s.vectorCosts[s.searchCodes[0]], v.forward.sub(predicted.forward)) +
		cost(&s.vectorCosts[s.searchCodes[1]], v.backward.sub(predicted.backward)) +
		s.compareFinal.functions[blocks.Size16](s, m.source[0].pixels(0, 0), m.scratch, stride, 16)
}

// pairSteps has the small changes to try for the vectors of two pictures. Each second step is the opposite of the step before
// it, except in the groups of FFmpeg.
var pairSteps = func() (steps []vectorPair) {
	for _, v := range [80][4]int{
		{0, 0, 0, 1}, {0, 0, 0, -1}, {0, 0, 1, 0}, {0, 0, -1, 0}, {0, 1, 0, 0}, {0, -1, 0, 0}, {1, 0, 0, 0}, {-1, 0, 0, 0},
		{0, 0, 1, 1}, {0, 0, -1, -1}, {0, 1, 1, 0}, {0, -1, -1, 0}, {1, 1, 0, 0}, {-1, -1, 0, 0}, {1, 0, 0, 1}, {-1, 0, 0, -1},
		{0, 1, 0, 1}, {0, -1, 0, -1}, {1, 0, 1, 0}, {-1, 0, -1, 0},
		{0, 0, -1, 1}, {0, 0, 1, -1}, {0, -1, 1, 0}, {0, 1, -1, 0}, {-1, 1, 0, 0}, {1, -1, 0, 0}, {1, 0, 0, -1}, {-1, 0, 0, 1},
		{0, -1, 0, 1}, {0, 1, 0, -1}, {-1, 0, 1, 0}, {1, 0, -1, 0},
		{0, 1, 1, 1}, {0, -1, -1, -1}, {1, 1, 1, 0}, {-1, -1, -1, 0}, {1, 1, 0, 1}, {-1, -1, 0, -1}, {1, 0, 1, 1}, {-1, 0, -1, -1},
		{0, -1, 1, 1}, {0, 1, -1, -1}, {-1, 1, 1, 0}, {1, -1, -1, 0}, {1, 1, 0, -1}, {-1, -1, 0, 1}, {1, 0, -1, 1}, {-1, 0, 1, -1},
		{0, 1, -1, 1}, {0, -1, 1, -1}, {1, -1, 1, 0}, {-1, 1, -1, 0}, {-1, 1, 0, 1}, {1, -1, 0, -1}, {1, 0, 1, -1}, {-1, 0, -1, 1},
		{0, 1, 1, -1}, {0, -1, -1, 1}, {1, 1, -1, 0}, {-1, -1, 1, 0}, {1, -1, 0, 1}, {-1, 1, 0, -1}, {-1, 0, 1, 1}, {1, 0, -1, -1},
		{1, 1, 1, 1}, {-1, -1, -1, -1},
		{1, 1, 1, -1}, {-1, -1, -1, 1}, {1, 1, -1, 1}, {-1, -1, 1, -1}, {1, -1, 1, 1}, {-1, 1, -1, -1}, {-1, 1, 1, 1}, {1, -1, -1, -1},
		{1, 1, -1, -1}, {-1, -1, 1, 1}, {1, -1, -1, 1}, {-1, 1, 1, -1}, {1, -1, 1, -1}, {-1, 1, -1, 1},
	} {
		steps = append(steps, vectorPair{point{v[0], v[1]}, point{v[2], v[3]}})
	}
	return steps
}()

// refinePair finds the best vectors for the average of two pictures. It starts with the best vector of each picture.
//
// It returns the score.
func (s *slice) refinePair() int {
	t, xy, shift := &s.vectors, s.xy, s.vectorShift
	predicted := vectorPair{t.bothForward[xy-1].point(), t.bothBackward[xy-1].point()}
	best := vectorPair{t.forward[xy].point(), t.backward[xy].point()}
	low := point{s.motion.limits.low.x << shift, s.motion.limits.low.y << shift}
	high := point{s.motion.limits.high.x << shift, s.motion.limits.high.y << shift}

	var known [256]bool // Pairs with the same hash as a pair that was measured.
	known[best.hash()&255] = true
	score := s.measurePair(best, predicted)
	// isPermitted compares only the coordinates that change with the limits at their side.
	isPermitted := func(v, step vectorPair) bool {
		check := func(v, step, low, high int) bool { return (step <= 0 || v <= high) && (step >= 0 || v >= low) }
		return check(v.forward.x, step.forward.x, low.x, high.x) && check(v.forward.y, step.forward.y, low.y, high.y) &&
			check(v.backward.x, step.backward.x, low.x, high.x) && check(v.backward.y, step.backward.y, low.y, high.y)
	}
	isInside := func(v vectorPair) bool { return v.forward.inside(low, high) && v.backward.inside(low, high) }

	limit := [5]int{0, 8, 32, 64, 80}[s.options.refineBoth]
	for changed := limit > 0; changed; {
		changed = false
		borderDistance := 0
		for i, step := range pairSteps[:limit] {
			v := best.add(step)
			index := v.hash() & 255
			if i < 8 {
				if known[index] || !isPermitted(v, step) {
					continue
				}
			} else {
				if borderDistance <= 0 && !isInside(v) {
					known[index] = true
				}
				if known[index] {
					continue
				}
			}
			known[index] = true
			if next := s.measurePair(v, predicted); next < score {
				best, score, changed = v, next, true
				if i < 8 {
					continue
				}
				if borderDistance--; borderDistance <= 0 {
					borderDistance = min(
						high.x-max(v.forward.x, v.backward.x), min(v.forward.x, v.backward.x)-low.x,
						high.y-max(v.forward.y, v.backward.y), min(v.forward.y, v.backward.y)-low.y)
				}
			}
		}
	}
	t.bothForward[xy], t.bothBackward[xy] = best.forward.vector(), best.backward.vector()
	return score
}

// estimateDirect finds the correction for the vectors of the direct mode.
//
// It returns the score. The score is larger than 256*256*16 if the mode is not possible.
func (s *slice) estimateDirect() int {
	m, table, xy, shift := &s.motion, s.vectors.direct, s.xy, s.vectorShift
	m.costs = &s.vectorCosts[1]
	low, high := point{-32 >> shift, -32 >> shift}, point{31 >> shift, 31 >> shift}
	s.vectorType = motion16x16
	count := 1
	if s.next.types[xy] == motion8x8 {
		s.vectorType, count = motion8x8, 4
	}
	corner := point{16 * s.mbX, 16 * s.mbY}
	for i := range count {
		located := s.next.vectors[s.blocks[i]].point()
		block := point{(i & 1) << (shift + 3), (i >> 1) << (shift + 3)} // The position in the macroblock.
		// scaled returns the vector for a distance in time.
		scaled := func(distance int) point {
			v := located.scale(distance)
			return point{v.x / s.referenceDistance, v.y / s.referenceDistance}.add(block)
		}
		basis := scaled(s.pastDistance)
		m.coLocated[i], m.directBasis[i], m.directBackward[i] = located, basis, scaled(s.pastDistance-s.referenceDistance)

		// Both vectors must stay near the picture. The value 1 makes the calculation of the limits simple.
		other := basis.sub(located)
		largest := point{max(basis.x, other.x), max(basis.y, other.y)}.shift(shift).add(corner).add(point{1, 1})
		smallest := point{min(basis.x, other.x), min(basis.y, other.y)}.shift(shift).add(corner).sub(point{1, 1})
		high = point{min(high.x, s.width-largest.x), min(high.y, s.height-largest.y)}
		low = point{max(low.x, -16-smallest.x), max(low.y, -16-smallest.y)}
	}
	if !(point{}).inside(low, high) {
		table[xy] = vector{}
		return 256*256*256*64 - 1
	}
	m.limits.low, m.limits.high = low, high
	m.direct, m.predicted = true, point{}

	clip := func(v vector) point { return v.point().clip(low.scale(1<<shift), high.scale(1<<shift)) }
	n := predictors{left: clip(table[xy-1])}
	if !s.firstLine {
		n.top, n.topRight = clip(table[xy-s.mbStride]), clip(table[xy-s.mbStride+1])
		n.median = medianPoint(n.left, n.top, n.topRight)
	}
	p := s.newProbe(blocks.Size16, 16, 0, 0)
	p.search(&n, table, 1<<16>>shift)
	if m.still {
		p.best = point{}
	} else if s.quarter {
		finishQuarter(&p)
	} else {
		finishHalf(&p)
	}
	if s.options.compareSub != s.options.compareFinal && !m.still {
		m.direct = false // As in FFmpeg, this comparison uses the correction as a usual vector.
		p.score = p.measureFinal(p.best)
	}
	m.direct = false
	s.setLimits()
	table[xy] = p.best.vector()
	return p.score
}

// estimateB finds the vectors and the types for a macroblock of a B-picture.
func (s *slice) estimateB() {
	m, xy, t := &s.motion, s.xy, &s.vectors
	s.setWindows(true)
	s.setLimits()
	m.still = false
	if s.hasDirect && s.next.skipped[xy] {
		s.addDifference(s.estimateDirect())
		s.candidates[xy] = candidateDirectZero
		return
	}
	s.setPenalties()
	direct := noScore
	if s.hasDirect {
		direct = s.estimateDirect()
	}
	between, before := s.next.pts-s.previous.pts, s.current.pts-s.previous.pts
	unit := int64(1) << (16 - s.vectorShift)
	final := m.penalty.final
	forward := s.estimateDirection(t.forward, 0, s.searchCodes[0], int(before*unit/between)) + 3*final
	backward := s.estimateDirection(t.backward, 2, s.searchCodes[1], int((before-between)*unit/between)) + 2*final
	m.still = false
	both := s.refinePair() + final
	forwardFields, backwardFields := noScore, noScore
	if s.options.flags.Has(avcodec.FlagFieldMotion) {
		m.costs = &s.vectorCosts[s.searchCodes[0]]
		forwardFields = s.searchFields(0, &t.bFields[0], &t.bSelect[0], t.forward[xy].point())
		m.costs = &s.vectorCosts[s.searchCodes[1]]
		backwardFields = s.searchFields(2, &t.bFields[1], &t.bSelect[1], t.backward[xy].point())
	}

	kind, score := candidateForward, forward
	if direct <= score {
		kind, score = candidateDirect, direct
	}
	for _, c := range [4]struct {
		kind  candidates
		score int
	}{
		{candidateBackward, backward}, {candidateBoth, both},
		{candidateForwardFields, forwardFields}, {candidateBackwardFields, backwardFields},
	} {
		if c.score < score {
			kind, score = c.kind, c.score
		}
	}
	s.addDifference(score)
	if s.options.decision != decideSimple {
		kind = candidateForward | candidateBackward | candidateBoth | candidateDirect
		if forwardFields < noScore {
			kind |= candidateForwardFields
		}
		if backwardFields < noScore {
			kind |= candidateBackwardFields
		}
		if forwardFields < noScore && backwardFields < noScore {
			kind |= candidateBothFields
		}
		if direct > 256*256*16 {
			kind &^= candidateDirect
		} else if s.hasDirect && s.options.has(flagMoveZero) && t.direct[xy] != (vector{}) {
			kind |= candidateDirectZero
		}
	}
	s.candidates[xy] = kind
}

// addDifference writes an estimate of the errors in a macroblock of a B-picture.
//
// Parameters:
//   - score: the score of the best type.
func (s *slice) addDifference(score int) {
	difference := int((uint32(score)*uint32(score) + 128*256) >> 16)
	s.motion.differenceSum += difference
	s.differences[s.xy] = uint16(difference)
}

// bestCode finds the best code for the range of the vectors in a picture.
//
// Parameters:
//   - table: the vectors.
//   - kinds: the types of macroblocks that use the vectors.
func (e *encoder) bestCode(table []vector, kinds candidates) int {
	if e.options.method == methodZero || !e.hasRanges {
		return 1
	}
	limit := e.options.searchRange
	if limit == 0 {
		limit = math.MaxInt32 / 2
	}
	limit = min(limit, e.rangeLimit)
	var scores [8]int
	for i := range scores {
		scores[i] = e.mbWidth * e.mbHeight * (8 - i)
	}
	for y := range e.mbHeight {
		for x := range e.mbWidth {
			xy := e.mbIndex(x, y)
			v := table[xy].point()
			if e.candidates[xy]&kinds == 0 || max(v.x, v.y) >= limit || min(v.x, v.y) < -limit {
				continue
			}
			if e.kind == avutil.PictureB || e.differences[xy] < e.variances[xy] {
				for i := range scores[:min(8, max(e.smallestCode(v.x), e.smallestCode(v.y)))] {
					scores[i] -= 170
				}
			}
		}
	}
	best, bestScore := -1, -10000000
	for i, score := range scores[1:] {
		if score > bestScore {
			best, bestScore = i+1, score
		}
	}
	return best
}

// vectorRange returns the largest vector for a code, plus one.
//
// Parameters:
//   - code: the code for the range.
func (e *encoder) vectorRange(code int) int {
	limit := e.smallestRange << code
	if e.options.searchRange != 0 {
		limit = min(limit, e.options.searchRange)
	}
	return limit
}

// removeLongBlocks removes the type with four vectors if one of the vectors is too long.
//
// Parameters:
//   - kind: the type to use instead.
func (e *encoder) removeLongBlocks(kind candidates) {
	if !e.options.flags.Has(avcodec.FlagFourVectors) {
		return
	}
	limit := e.vectorRange(e.forwardCode)
	for y := range e.mbHeight {
		for x := range e.mbWidth {
			xy := e.mbIndex(x, y)
			if e.candidates[xy]&candidateInter4 == 0 {
				continue
			}
			for _, i := range e.blockIndexes(x, y) {
				if v := e.current.vectors[i].point(); max(v.x, v.y) >= limit || min(v.x, v.y) < -limit {
					e.candidates[xy] = e.candidates[xy]&^candidateInter4 | kind
					e.current.isIntra[xy] = kind == candidateIntra
				}
			}
		}
	}
}

// removeLong limits the vectors that are too long for the code, or removes their type.
//
// Parameters:
//   - table: the vectors.
//   - selections, reference: the fields that the vectors use, and the field of the table. The first one is nil for frames.
//   - code: the code for the range.
//   - kinds: the types that use the vectors.
//   - truncate: true to limit the vectors, and false to use intra macroblocks.
func (e *encoder) removeLong(table []vector, selections []uint8, reference, code int, kinds candidates, truncate bool) {
	limit := e.vectorRange(code)
	low, high := point{-limit, -limit}, point{limit - 1, limit - 1}
	if selections != nil {
		low.y, high.y = -(limit >> 1), limit>>1-1
	}
	for y := range e.mbHeight {
		for x := range e.mbWidth {
			xy := e.mbIndex(x, y)
			if e.candidates[xy]&kinds == 0 || selections != nil && int(selections[xy]) != reference {
				continue
			}
			v := table[xy].point()
			if v.inside(low, high) {
				continue
			}
			if truncate {
				table[xy] = v.clip(low, high).vector()
			} else {
				e.candidates[xy] = e.candidates[xy]&^kinds | candidateIntra
				table[xy] = vector{}
			}
		}
	}
}
