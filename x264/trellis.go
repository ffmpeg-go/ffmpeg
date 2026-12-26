// The search for the best levels
// Copyright (C) 2003-2025 x264 project
//
// This file is part of ffmpeg-go.
//
// ffmpeg-go is free software; you can redistribute it and/or modify
// it under the terms of the GNU General Public License as published by
// the Free Software Foundation; either version 2 of the License, or
// (at your option) any later version.
//
// ffmpeg-go is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU General Public License for more details.

// Ported to Go from encoder/rdo.c in x264 core 165, commit b35605ac.

package x264

// trellisNode is the best sequence of levels for one state of the arithmetic coder. The state is the node in the coder of the
// levels. Refer to [levelContexts].
type trellisNode struct {
	score  uint64
	index  int32    // The index of the last level in the tree.
	states [4]uint8 // The states of the contexts 0, 4, 8 and 9.
}

// trellisLevel is a level in the tree. The tree starts at the first level in the stream, because the coder writes the last level
// first.
type trellisLevel struct {
	next  uint16
	level uint16
}

// A node with the score deadScore has no sequence. The first score is firstScore, thus the scores never become negative.
const (
	deadScore  = ^uint64(0)
	firstScore = uint64(1) << 60
)

// lambdaBits is the number of bits for the fraction of the scores.
const lambdaBits = 4

// trellis is the search for the best levels of a block.
type trellis struct {
	factors  []uint32 // The factors for the quantization.
	bias     []uint32
	inverse  []int32 // The factors for the inverse of the quantization, in the scale of the forward transform.
	scan     []uint8
	category int
	lambda   int
	first    int // The first coefficient: 1 if the block does not have a mean value.
	chroma   bool
	means    bool
	index    int
}

// factor returns the factor for a coefficient.
//
// Parameters:
//   - at: the position of the coefficient.
func (t *trellis) factor(at uint8) int {
	if t.means {
		return int(t.factors[0] >> 1)
	}
	return int(t.factors[at])
}

// restore returns the coefficient for a level.
//
// Parameters:
//   - at: the position of the coefficient.
//   - level: the level.
func (t *trellis) restore(at uint8, level int) int {
	factor := int(t.inverse[0]) << 1
	if !t.means {
		factor = int(t.inverse[at])
	}
	return (factor*level + 128) >> 8
}

// trellisBuffers has the memory for the trellis search.
type trellisBuffers struct {
	nodes    [2][8]trellisNode
	tree     [64 * 8 * 2]trellisLevel
	used     int
	original block8
	levels   block8
	states   [10]uint8 // The states of the contexts for the levels.
	lambda   uint64
}

// withSign returns a number with the sign of a different number.
//
// Parameters:
//   - v: the number.
//   - sign: the different number.
func withSign(v, sign int) int {
	if sign < 0 {
		return -v
	}
	return v
}

// scoreOf returns the cost of a number of bits.
//
// Parameters:
//   - size: the number of bits, with 8 bits for the fraction.
//   - lambda: the cost of a bit.
func scoreOf(size int, lambda uint64) uint64 { return uint64(size) * lambda >> (8 - lambdaBits) }

// put adds a level to the tree.
//
// Parameters:
//   - node: the node that gets the level.
//   - next: the index of the level after this one.
//   - level: the absolute level.
func (b *trellisBuffers) put(node *trellisNode, next int32, level int) {
	b.tree[b.used] = trellisLevel{next: uint16(next), level: uint16(level)}
	node.index = int32(b.used)
	b.used++
}

// suffixSize returns the number of bits for the part of a level that has equal probabilities.
//
// Parameters:
//   - level: the absolute level.
func suffixSize(level int) int {
	if level < 15 {
		return 0
	}
	return unsignedSize(level-15) << 8
}

// addZero continues all sequences with a zero.
//
// Parameters:
//   - current, before: the nodes after and before the level.
//   - high: a sequence has a level greater than one.
//   - change: the additional score for the sequence without levels.
func (b *trellisBuffers) addZero(current, before *[8]trellisNode, high bool, change uint64) {
	count := 8
	if !high {
		count = 4
		current[0].score, current[0].index = before[0].score+change, before[0].index
	}
	for j := 1; j < count; j++ {
		if int64(before[j].score) >= 0 {
			current[j].score, current[j].states = before[j].score, before[j].states
			b.put(&current[j], before[j].index, 0)
		}
	}
}

// addLevel continues all sequences with a level that is not zero.
//
// Parameters:
//   - current, before, high: refer to [trellisBuffers.addZero].
//   - level: the absolute level.
//   - alone, error: the squared error if this is the only level, and the squared error in the other sequences.
//   - costs: the numbers of bits for the position: for a zero, for a level, and for the last level.
//   - lastContext: the context for the node 7.
func (b *trellisBuffers) addLevel(
	current, before *[8]trellisNode, high bool, level int, alone, error uint64, costs *[3]int, lastContext int,
) {
	greater := toInt(level > 1)
	run := &levelRuns[min(level-1, 14)]
	suffix := suffixSize(level)
	first, count := toInt(high), 4+4*toInt(high)
	for j := first; j < count; j++ {
		node := &before[j]
		if j > 0 && int64(node.score) < 0 {
			continue
		}
		score, size := node.score+error, costs[1]
		if j == 0 {
			score, size = node.score+alone, costs[2]
		}
		context := int(firstLevelContexts[j])
		state := b.states[context]
		if j >= 3 {
			state = node.states[context>>2]
		}
		size += int(symbolCosts[state^uint8(greater)])
		var stateGreater uint8
		next, contextGreater := nodesAfterOne[j], 0
		if greater != 0 {
			next = nodesAfterGreater[j]
			contextGreater = int(levelContexts[j])
			if j == 7 {
				contextGreater = lastContext
			}
			stateGreater = b.states[contextGreater]
			if j >= 6 {
				stateGreater = node.states[contextGreater-6]
			}
			size += int(run.costs[stateGreater]) + suffix
		} else {
			size += 256
		}
		score += scoreOf(size, b.lambda)

		target := &current[next]
		if score >= target.score {
			continue
		}
		target.score = score
		if j == 2 || j <= 3 && next == 4 {
			target.states = [4]uint8{b.states[0], b.states[4], b.states[8], b.states[9]}
		} else if j >= 3 {
			target.states = node.states
		}
		if j >= 3 {
			target.states[context>>2] = nextStates[state][greater]
		}
		if greater != 0 && next == 7 {
			target.states[contextGreater-6] = run.states[stateGreater]
		}
		b.put(target, node.index, level)
	}
}

// onlyMean finds the best level for a block that has only a mean value.
//
// Parameters:
//   - t: the parameters.
//   - coefficient: the coefficient.
//   - level: the level.
//   - cost: the number of bits for the position.
func (b *trellisBuffers) onlyMean(t *trellis, coefficient, level, cost int, weight uint32) int {
	best, result := deadScore, 0
	size := abs(level)
	for v := size - 1; v <= size; v++ {
		// The decoder rounds the mean value of such a block.
		d := coefficient - (withSign(t.restore(0, v), coefficient)+8)&^15
		score := uint64(d * d * int(weight))
		if v != 0 {
			prefix := min(v-1, 14)
			bits := cost + int(symbolCosts[b.states[1]^uint8(toInt(prefix > 0))]) + int(levelRuns[prefix].costs[b.states[5]])
			score += scoreOf(bits+suffixSize(v), b.lambda)
		}
		if score < best {
			best, result = score, v
		}
	}
	return withSign(result, coefficient)
}

// quantizeWithTrellis finds the levels with the best cost for the arithmetic code. It tells if a level is not zero.
//
// Parameters:
//   - d: the coefficients. They change to the levels.
//   - t: the parameters.
func (h *coder[P]) quantizeWithTrellis(d []int32, t *trellis) bool {
	b := &h.trellisStates
	count := len(d)
	large := count == 64
	weights, squares := transformWeights4[:], squaredWeights4[:]
	if large {
		weights, squares = transformWeights8[:], squaredWeights8[:]
	}
	copy(b.original[:], d)
	if t.means {
		if !quantizeMeans(d, t.factors[0]>>1, t.bias[0]<<1) {
			return false
		}
	} else if !quantize(d, t.factors, t.bias) {
		return false
	}
	levels := b.levels[:count]
	scanBlock(levels, d, t.scan)
	last := lastNonzero(levels)

	category := t.category
	if category == catChromaDC && count == 8 {
		category = tallChromaCategory
	}
	contexts := &contextsFor[toInt(h.mb.interlaced)][category]
	states := &h.cabac.states
	cost := func(context uint16, bit uint8) int { return int(symbolCosts[(states[context&1023]^bit)&127]) }
	copy(b.states[:], states[contexts.level:])
	b.lambda = uint64(t.lambda)
	if last == 0 && !t.means {
		size := cost(contexts.significant[0], 1) + cost(contexts.last[0], 1)
		d[0] = int32(b.onlyMean(t, int(b.original[0]), int(levels[0]), size, squares[0]))
		return d[0] != 0
	}

	current, before := &b.nodes[0], &b.nodes[1]
	for j := range current {
		current[j] = trellisNode{score: deadScore}
	}
	current[0].score = firstScore
	b.tree[0], b.used = trellisLevel{}, 1
	lastContext := pick(t.chroma && t.means, 8, 9)
	high := false
	var source []int32 // The coefficients of the source, if the encoder must keep the detail.
	if h.mb.psyTrellis != 0 && !t.means && !t.chroma {
		if large {
			source = h.mb.pic.sourceLarge[t.index&3][:]
		} else {
			source = h.mb.pic.sourceSmall[t.index&15][:]
		}
	}
	for i := last; i >= t.first; i-- {
		if levels[i] == 0 {
			if !high {
				current[0].score -= scoreOf(cost(contexts.significant[i], 0), b.lambda)
			}
			for j := 1; j < 4+4*toInt(high); j++ {
				b.put(&current[j], current[j].index, 0)
			}
			continue
		}
		at := t.scan[i]
		coefficient := int(b.original[at])
		size, level := abs(coefficient), abs(int(levels[i]))
		current, before = before, current
		for j := toInt(high); j < 8; j++ {
			current[j].score = deadScore
		}
		var costs [3]int
		if i < count-1 || high {
			one := cost(contexts.significant[i], 1)
			costs = [3]int{cost(contexts.significant[i], 0), cost(contexts.last[i], 0) + one, cost(contexts.last[i], 1) + one}
		}

		// The search has only the level and the level minus one.
		var alone, others [2]uint64
		for k := range 2 {
			restored := t.restore(at, level-1+k)
			difference := size - restored
			weight := 256
			if !t.means {
				weight = int(squares[at])
			}
			v := difference * difference * weight
			if source != nil && i > 0 {
				// A large coefficient keeps the detail of the source.
				predicted := int(source[at]) - coefficient
				v -= int(weights[at]) * h.mb.psyTrellis * abs(restored+withSign(predicted, coefficient))
			}
			others[k], alone[k] = uint64(v), uint64(v)
			if i == 0 && !t.means && !high {
				difference = coefficient - (withSign(restored, coefficient)+8)&^15
				alone[k] = uint64(difference * difference * weight)
			}
		}
		switch level {
		case 1:
			others[0] += scoreOf(costs[0], b.lambda)
			b.addZero(current, before, high, alone[0]-others[0])
			b.addLevel(current, before, high, 1, alone[1]-others[0], others[1]-others[0], &costs, lastContext)
		default:
			b.addLevel(current, before, high, level-1, alone[0], others[0], &costs, lastContext)
			b.addLevel(current, before, high, level, alone[1], others[1], &costs, lastContext)
			high = true
		}
	}

	best := toInt(high)
	for j := best + 1; j < 4+4*toInt(high); j++ {
		if current[j].score < current[best].score {
			best = j
		}
	}
	if best == 0 {
		if count == 16 && !t.means {
			clear(d)
		}
		return false
	}
	index := current[best].index
	for i := t.first; i <= last; i++ {
		at := t.scan[i]
		d[at] = int32(withSign(int(b.tree[index].level), int(d[at])))
		index = int32(b.tree[index].next)
	}
	return true
}

// levelSearch is the search for the best levels of 16 coefficients for the codes with a variable length.
type levelSearch struct {
	levels     block4
	choices    [2]block4 // The levels that the search can select: the nearest level minus one, and the nearest level.
	mask       uint      // It has a bit for each level that is not zero.
	rounding   uint      // It has a bit for each coefficient with the nearest level.
	distortion [16]int   // The additional error of the first choice. It is zero if the search must not change the level.
}

// quantizeWithSearch changes one level at a time while the cost becomes smaller. It tells if a level is not zero. The codes with
// a variable length have too many states for a trellis.
//
// Parameters:
//   - d: the coefficients. They change to the levels.
//   - t: the parameters.
//   - quarter: the quarter of the coefficients of an 8x8 block, or -1 for a different block.
func (h *coder[P]) quantizeWithSearch(d []int32, t *trellis, quarter int) bool {
	const half = 1 << 15
	c := &h.cavlcSizer
	count, step, start, end := len(d), 1, t.first, len(d)-1
	weights, squares := transformWeights4[:], squaredWeights4[:]
	source := h.mb.pic.sourceSmall[t.index&15][:]
	if quarter >= 0 {
		weights, squares = transformWeights8[:], squaredWeights8[:]
		count, step, start, end = 16, 4, quarter, 60+quarter
		source = h.mb.pic.sourceLarge[t.index&15>>2][:]
	}
	var table uint8
	switch {
	case t.chroma && t.means:
		table = uint8(3 + count>>2)
	case t.means:
		table = tokenTables[h.mb.cache.predictNonzero((t.index-lumaDC)*16)]
	default:
		table = tokenTables[h.mb.cache.predictNonzero(t.index)]
	}

	last := end
	for last >= start && abs(int(d[t.scan[last]]))*t.factor(t.scan[last]) < half {
		last -= step
	}
	if last < start {
		t.clearLevels(d, start, end, step)
		return false
	}
	if quarter >= 0 {
		last >>= 2
	}

	var s levelSearch
	for i, j := t.first, start; i <= last; i, j = i+1, j+step {
		at := t.scan[j]
		coefficient := int(d[at])
		size, factor := abs(coefficient), t.factor(at)
		nearest := (half + size*factor) >> 16
		s.choices[1][i] = int32(withSign(nearest, coefficient))
		s.levels[i] = s.choices[1][i]
		s.choices[0][i] = s.choices[1][i]
		if nearest != 0 {
			restored1, restored0 := t.restore(at, nearest), t.restore(at, nearest-1)
			d1, d0 := size-restored1, size-restored0
			weight := 256
			if !t.means {
				weight = int(squares[at])
			}
			s.distortion[i] = (d0*d0 - d1*d1) * weight
			if h.mb.psyTrellis != 0 && j > 0 && !t.means && !t.chroma {
				predicted := int(source[at]) - coefficient
				detail0 := abs(predicted + withSign(restored0, coefficient))
				detail1 := abs(predicted + withSign(restored1, coefficient))
				s.distortion[i] += (detail0 - detail1) * h.mb.psyTrellis * int(weights[at])
			}
			s.choices[0][i] = int32(withSign(nearest-1, coefficient))
			// The search starts with a rounding between the two choices.
			if (half/2+size*factor)>>16 != nearest {
				s.levels[i] = s.choices[0][i]
			} else {
				s.rounding |= 1 << i
			}
		}
		s.mask |= uint(toInt(s.levels[i] != 0)) << i
	}

	lambda := t.lambda << lambdaBits
	cost := func(mask uint) int {
		c.startCount()
		if mask == 0 {
			c.code(emptyTokens[table])
		} else {
			c.levels(t.category, int(table), s.levels[t.first:count])
		}
		return c.size * lambda
	}
	for score := cost(s.mask); ; {
		best, bestScore, bestChange := -1, score, 0
		for i := t.first; i <= last; i++ {
			if s.distortion[i] == 0 {
				continue
			}
			choice := (s.rounding>>i ^ 1) & 1
			change := s.distortion[i]
			if choice == 1 {
				change = -change
			}
			old := s.levels[i]
			s.levels[i] = s.choices[choice][i]
			if v := change + cost(s.mask&^(1<<i)|uint(toInt(s.levels[i] != 0))<<i); v < bestScore {
				best, bestScore, bestChange = i, v, change
			}
			s.levels[i] = old
		}
		if best < 0 {
			break
		}
		score = bestScore - bestChange
		s.rounding ^= 1 << best
		s.levels[best] = s.choices[s.rounding>>best&1][best]
		s.mask = s.mask&^(1<<best) | uint(toInt(s.levels[best] != 0))<<best
		s.distortion[best] = 0
	}
	if s.mask == 0 {
		t.clearLevels(d, start, end, step)
		return false
	}
	for i, j := t.first, start; i < count; i, j = i+1, j+step {
		d[t.scan[j]] = s.levels[i]
	}
	return true
}

// clearLevels sets the levels of a block to zero. The levels of the mean values do not change, because the caller does not use
// them.
//
// Parameters:
//   - d: the levels.
//   - start, end, step: the levels of a quarter of an 8x8 block.
func (t *trellis) clearLevels(d []int32, start, end, step int) {
	switch {
	case t.means:
	case step == 1:
		clear(d)
	default:
		for i := start; i <= end; i += step {
			d[t.scan[i]] = 0
		}
	}
}

// search selects the method for the code of the stream. It tells if a level is not zero.
//
// Parameters:
//   - d: the coefficients. They change to the levels.
//   - t: the parameters.
func (h *coder[P]) searchLevels(d []int32, t *trellis) bool {
	if h.param.CABAC {
		return h.quantizeWithTrellis(d, t)
	}
	return h.quantizeWithSearch(d, t, -1)
}

// newTrellis4 returns the parameters for blocks with the matrices of 4x4 coefficients.
//
// Parameters:
//   - matrix, quantizer: the parameters for the quantization.
//   - category: the category.
//   - intra, chroma: the type of the macroblock and of the plane.
//   - index: the index of the block.
func (h *coder[P]) newTrellis4(matrix, quantizer, category int, intra, chroma bool, index int) *trellis {
	h.scratch.trellis = trellis{ // The garbage collector is slow if each block has new memory.
		factors: h.matrices.quant4[matrix][quantizer][:], bias: h.matrices.fullBias4[matrix][quantizer][:],
		inverse: h.matrices.unquant4[matrix][quantizer][:], scan: scan4[toInt(h.mb.interlaced)][:], category: category,
		lambda: h.mb.trellisLambda[toInt(chroma)][toInt(intra)], chroma: chroma, index: index,
	}
	return &h.scratch.trellis
}

// trellis4 quantizes a block of 4x4 coefficients. It tells if a level is not zero.
//
// Parameters:
//   - d: the coefficients. They change to the levels.
//   - matrix, quantizer, category, intra, chroma, index: refer to [coder.newTrellis4].
func (h *coder[P]) trellis4(d *block4, matrix, quantizer, category int, intra, chroma bool, index int) bool {
	t := h.newTrellis4(matrix, quantizer, category, intra, chroma, index)
	switch category {
	case catLumaAC, catChromaAC, catBlueAC, catRedAC:
		t.first = 1
	}
	return h.searchLevels(d[:], t)
}

// trellisMeans16 quantizes the mean values of a plane with the size of the luma. It tells if a level is not zero.
//
// Parameters: refer to [coder.trellis4].
func (h *coder[P]) trellisMeans16(d *block4, matrix, quantizer, category, index int) bool {
	t := h.newTrellis4(matrix, quantizer, category, true, false, index)
	t.means = true
	return h.searchLevels(d[:], t)
}

// chromaScans has the order of the mean values of the chroma for the two formats.
var chromaScans = [2][]uint8{{0, 1, 2, 3}, {0, 2, 1, 4, 6, 3, 5, 7}}

// trellisChromaMeans quantizes the mean values of a chroma plane. It tells if a level is not zero.
//
// Parameters:
//   - d: the coefficients, 4 or 8. They change to the levels.
//   - quantizer, intra, index: refer to [coder.trellis4].
func (h *coder[P]) trellisChromaMeans(d []int32, quantizer int, intra bool, index int) bool {
	t := h.newTrellis4(matrixFor(true, intra), quantizer, catChromaDC, intra, true, index)
	t.means = true
	t.scan = chromaScans[toInt(len(d) == 8)]
	return h.searchLevels(d, t)
}

// trellis8 quantizes a block of 8x8 coefficients. It tells if a level is not zero.
//
// Parameters: refer to [coder.trellis4].
func (h *coder[P]) trellis8(d *block8, matrix, quantizer, category int, intra, chroma bool, index int) bool {
	t := &h.scratch.trellis
	*t = trellis{
		factors: h.matrices.quant8[matrix][quantizer][:], bias: h.matrices.fullBias8[matrix][quantizer][:],
		inverse: h.matrices.unquant8[matrix][quantizer][:], scan: scan8[toInt(h.mb.interlaced)][:], category: category,
		lambda: h.mb.trellisLambda[toInt(chroma)][toInt(intra)], chroma: chroma, index: index,
	}
	if h.param.CABAC {
		return h.quantizeWithTrellis(d[:], t)
	}
	// The codes with a variable length divide the block into four parts.
	t.category = catLuma4x4
	nonzero := false
	for i := range 4 {
		t.index = 4*index + i
		some := h.quantizeWithSearch(d[:], t, i)
		h.mb.cache.nonzero[cacheIndex[t.index]] = uint8(toInt(some))
		nonzero = nonzero || some
	}
	h.mb.cache.setCounts8(4*index, 0)
	return nonzero
}
