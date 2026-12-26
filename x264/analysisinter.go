// The decision about inter macroblocks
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

// Ported to Go from encoder/analyse.c in x264 core 165, commit b35605ac.

package x264

import "math"

// noWeights has no weight for the three planes.
var noWeights [3]weight

// loadBlock prepares a search for a block of the source.
//
// Parameters:
//   - m: the search.
//   - size: the size of the block.
//   - x, y: the position of the block in the macroblock.
func (a *analysis[P]) loadBlock(m *motion[P], size blockSize, x, y int) {
	mb := &a.coder.mb
	m.size, m.x, m.y, m.costs = size, x, y, a.vectorCosts
	chroma := x>>a.chromaShiftX + y>>a.chromaShiftY*sourceStride
	m.sourceAt = [3]int{x + y*sourceStride, chroma, chroma}
	m.sumsAt = mb.pic.integralAt + x + y*mb.pic.stride
}

// loadReference selects the reference picture of a search.
//
// Parameters:
//   - m: the search.
//   - list, index: the reference picture.
func (a *analysis[P]) loadReference(m *motion[P], list, index int) {
	pic := &a.coder.mb.pic
	r := &pic.references[list][index]
	m.references, m.index, m.weights = r, index, &noWeights
	m.sums = pic.integrals[list][index]
	if a.header.kind == sliceP {
		m.whole, m.weights = pic.whole[index], &a.header.weights[index]
	} else {
		m.whole = wholeReference[P]{r[0].planes[0], r[0].at}
	}
}

// costOfReference returns the cost of the index of a reference picture.
//
// Parameters:
//   - list, index: the reference picture.
func (a *analysis[P]) costOfReference(list, index int) int { return int(a.referenceCosts[list][index]) }

// setReference stores the index of a reference picture in the cache.
//
// Parameters:
//   - list: the list.
//   - x, y, width, height: the block in units of four pixels.
//   - index: the reference picture.
func (a *analysis[P]) setReference(list, x, y, width, height, index int) {
	setRectangle(&a.coder.mb.cache.reference[list], x, y, width, height, int8(index))
}

// setVector stores a vector in the cache.
//
// Parameters:
//   - list, x, y, width, height: refer to [analysis.setReference].
//   - v: the vector.
func (a *analysis[P]) setVector(list, x, y, width, height int, v vector) {
	setRectangle(&a.coder.mb.cache.vectors[list], x, y, width, height, v)
}

// store puts the result of a search in the cache.
//
// Parameters:
//   - list: the list.
//   - m: the search.
func (a *analysis[P]) store(list int, m *motion[P]) {
	x, y, width, height := m.x/4, m.y/4, blockWidths[m.size]/4, blockHeights[m.size]/4
	a.setVector(list, x, y, width, height, m.vector)
	a.setReference(list, x, y, width, height, m.index)
}

// searchP16x16 finds the vector for a macroblock in a P slice. It can select a skipped macroblock.
func (a *analysis[P]) searchP16x16() {
	h, mb, l := a.coder, &a.coder.mb, &a.lists[0]
	limit := math.MaxInt32
	var threshold *int
	if a.earlyStop && mb.pic.referenceCounts[0] > 1 {
		threshold = &limit
	}
	var m motion[P]
	a.loadBlock(&m, size16x16, 0, 0)
	l.whole.cost = math.MaxInt32
	for i := range mb.pic.referenceCounts[0] {
		m.referenceCost = a.costOfReference(0, i)
		limit -= m.referenceCost
		a.loadReference(&m, 0, i)
		m.predicted = h.predictVector16(0, i)
		if mb.blindDuplicate == i {
			m.vector = l.candidates[0][0]
			h.refineDuplicate(&m, threshold)
		} else {
			var candidates [9]vector
			count := h.vectorCandidates(0, i, &candidates)
			h.search(&m, candidates[:count], threshold)
		}
		mb.vectors16[0][i][mb.at+1], l.candidates[i][0] = m.vector, m.vector

		if skip := mb.cache.skipVector; i == 0 && a.trySkip && m.cost-m.vectorCost < 300*a.lambda &&
			distance(m.vector, skip) <= 1 && h.canSkip(false) {
			mb.kind = typePSkip
			a.updateCache()
			return
		}
		m.cost += m.referenceCost
		limit += m.referenceCost
		if m.cost < l.whole.cost {
			l.whole = m
		}
	}
	a.setReference(0, 0, 0, 4, 4, l.whole.index)
	mb.kind = typePL0
	if a.exact > 0 {
		a.initDetail(a.exact >= 2 || h.param.Analysis.Inter&PartitionP4x4 != 0)
		if l.whole.index == 0 && l.whole.vector == mb.cache.skipVector && !a.forceIntra {
			mb.partition = part16x16
			a.setVector(0, 0, 0, 4, 4, l.whole.vector)
			l.exact16x16 = h.macroblockCost(a.lambda2)
			if mb.lumaPattern|mb.chromaPattern == 0 {
				mb.kind = typePSkip
			}
		}
	}
}

// distance returns the sum of the absolute differences of the components of two vectors.
//
// Parameters:
//   - a, b: the vectors.
func distance(a, b vector) int { return abs(int(a[0])-int(b[0])) + abs(int(a[1])-int(b[1])) }

// searchP8x8Mixed finds the vectors and the reference pictures for the blocks of 8x8 pixels in a P slice.
func (a *analysis[P]) searchP8x8Mixed() {
	h, mb, l := a.coder, &a.coder.mb, &a.lists[0]
	most, duplicate := mb.pic.referenceCounts[0]-1, mb.blindDuplicate
	mb.partition = part8x8

	// If the macroblock uses the first picture, the blocks use only the pictures of the neighbors.
	if a.earlyStop && most > 0 && (l.whole.index == 0 || l.whole.index == duplicate) && mb.typeTop > 0 && mb.typeLeft[0] > 0 {
		most = 0
		for _, at := range [6]int{-8 - 1, -8, -8 + 2, -8 + 4, -1, 2*8 - 1} {
			if r := int(mb.cache.reference[0][cacheStart+at]); r > most && r != duplicate {
				most = r
			}
		}
	}
	for i := 0; i <= most; i++ {
		l.candidates[i][0] = mb.vectors16[0][i][mb.at+1]
	}
	l.cost8x8 = 0
	var m motion[P]
	used := 0
	for part := range 4 {
		best := &l.parts8x8[part]
		a.loadBlock(&m, size8x8, part&1*8, part>>1*8)
		best.cost = math.MaxInt32
		for i := 0; i <= most || i == duplicate; {
			m.referenceCost = a.costOfReference(0, i)
			a.loadReference(&m, 0, i)
			a.setReference(0, part&1*2, part>>1*2, 2, 2, i)
			m.predicted = h.predictVector(0, 4*part, 2)
			if duplicate == i {
				m.vector = l.candidates[0][part+1]
				h.refineDuplicate(&m, nil)
			} else {
				h.search(&m, l.candidates[i][:part+1], nil)
			}
			m.cost += m.referenceCost
			l.candidates[i][part+1] = m.vector
			if m.cost < best.cost {
				*best = m
			}
			if i == most && most < duplicate {
				i = duplicate
			} else {
				i++
			}
		}
		a.store(0, best)
		a.satd8x8[0][part] = best.cost - (best.vectorCost + best.referenceCost)
		best.cost += a.costOfPartP8x8()
		l.cost8x8 += best.cost
		used |= best.index
	}
	// If all blocks use the first picture, the variable-length code has no indexes.
	if !h.param.CABAC && used == 0 {
		l.cost8x8 -= a.costOfReference(0, 0) * 4
	}
	mb.subPartitions = [4]partition{partL08x8, partL08x8, partL08x8, partL08x8}
}

// costOfPartP8x8 returns the cost of the type of an undivided 8x8 block in a P slice. The arithmetic code has almost no cost if
// the encoder does not divide blocks.
func (a *analysis[P]) costOfPartP8x8() int {
	if a.param.CABAC && a.param.Analysis.Inter&PartitionP4x4 == 0 {
		return 0
	}
	return a.lambda * int(partitionP[partL08x8])
}

// searchP8x8 finds the vectors for the blocks of 8x8 pixels in a P slice. The blocks use the reference picture of the macroblock.
func (a *analysis[P]) searchP8x8() {
	h, mb, l := a.coder, &a.coder.mb, &a.lists[0]
	index := l.whole.index
	if mb.blindDuplicate == index {
		index = 0
	}
	referenceCost := 0
	if h.param.CABAC || index != 0 {
		referenceCost = a.costOfReference(0, index)
	}
	mb.partition = part8x8
	candidates := &l.candidates[index]
	candidates[0] = l.whole.vector
	l.cost8x8 = 0
	for part := range 4 {
		m := &l.parts8x8[part]
		m.referenceCost = referenceCost
		a.loadBlock(m, size8x8, part&1*8, part>>1*8)
		a.loadReference(m, 0, index)
		m.predicted = h.predictVector(0, 4*part, 2)
		h.search(m, candidates[:part+1], nil)
		a.setVector(0, part&1*2, part>>1*2, 2, 2, m.vector)
		candidates[part+1] = m.vector
		a.satd8x8[0][part] = m.cost - m.vectorCost
		m.cost += referenceCost + a.costOfPartP8x8()
		l.cost8x8 += m.cost
	}
	if h.param.CABAC {
		// Three times the cost of the reference is a better approximation of the arithmetic code.
		l.cost8x8 -= referenceCost
	}
	mb.subPartitions = [4]partition{partL08x8, partL08x8, partL08x8, partL08x8}
}

// halves describes one of the two methods to divide a macroblock into two parts.
type halves struct {
	partition partition
	size      blockSize
	next      int // The distance to the second part, in blocks of 8x8 pixels.
	other     int // The distance to the second block of 8x8 pixels in the same part.
}

var (
	halves16x8 = halves{part16x8, size16x8, 2, 1}
	halves8x16 = halves{part8x16, size8x16, 1, 2}
)

// searchHalvesP finds the vectors for the two parts of a macroblock in a P slice. The parts use the reference pictures of their
// blocks of 8x8 pixels.
//
// Parameters:
//   - shape: the parts.
//   - parts: gets the results.
//   - estimate: the estimated cost of the second part.
//   - bestCost: the best cost of the other types.
//
// The result is the cost.
func (a *analysis[P]) searchHalvesP(shape *halves, parts *[2]motion[P], estimate, bestCost int) int {
	h, mb, l := a.coder, &a.coder.mb, &a.lists[0]
	mb.partition = shape.partition
	width, height := blockWidths[shape.size]/4, blockHeights[shape.size]/4
	var m motion[P]
	for i := range parts {
		best := &parts[i]
		first := i * shape.next
		second := first + shape.other
		x, y := first&1*8, first>>1*8
		r0, r1 := l.parts8x8[first].index, l.parts8x8[second].index
		indexes := [2]int{min(r0, r1), max(r0, r1)}
		a.loadBlock(&m, shape.size, x, y)
		best.cost = math.MaxInt32
		for _, index := range indexes[:1+toInt(r0 != r1)] {
			m.referenceCost = a.costOfReference(0, index)
			all := &l.candidates[index]
			candidates := [3]vector{all[0], all[first+1], all[second+1]}
			a.loadReference(&m, 0, index)
			a.setReference(0, x/4, y/4, width, height, index)
			m.predicted = h.predictVector(0, 4*first, width)
			if mb.blindDuplicate == index && indexes[0] == 0 {
				h.refineDuplicate(&m, nil) // It starts with the vector for the first picture.
			} else {
				h.search(&m, candidates[:], nil)
			}
			m.cost += m.referenceCost
			if m.cost < best.cost {
				*best = m
			}
		}
		if a.earlyStop && i == 0 && best.cost+estimate > bestCost*(4+toInt(a.exact > 0))/4 {
			return mostCost
		}
		a.store(0, best)
	}
	return parts[0].cost + parts[1].cost
}

// comparePartsChroma compares the chroma of an 8x8 block that has smaller parts.
//
// Parameters:
//   - parts: the parts.
//   - part: the index of the block of 8x8 pixels.
func (a *analysis[P]) comparePartsChroma(parts []motion[P], part int) int {
	h := a.coder
	var blue, red [16 * 8]P
	for i := range parts {
		m := &parts[i]
		width, height := blockWidths[m.size]/2, blockHeights[m.size]>>h.chromaShiftY
		at := m.x&7/2 + m.y&7>>h.chromaShiftY*16
		h.moveChroma(
			blue[at:], red[at:], 16, &m.references[1], m.index, int(m.vector[0])+4*m.x, int(m.vector[1])+4*m.y, width, height,
		)
		for plane, pix := range [2][]P{blue[at:], red[at:]} {
			if w := &m.weights[plane+1]; w.active {
				h.k.weigh(pix, 16, pix, 16, w, width, height)
			}
		}
	}
	at := part&1*4 + part>>1*8>>h.chromaShiftY*sourceStride
	compare := h.compare[h.chromaSizes[size8x8]]
	return compare(h.mb.source(1, at), sourceStride, blue[:], 16) + compare(h.mb.source(2, at), sourceStride, red[:], 16)
}

// searchSmallP finds the vectors for the parts of an 8x8 block in a P slice.
//
// Parameters:
//   - parts: gets the results.
//   - part: the index of the block of 8x8 pixels.
//   - size: the size of the parts.
//   - kind: the partition.
//   - candidate: a vector that is possibly good for the first part.
//
// The result is the cost.
func (a *analysis[P]) searchSmallP(parts []motion[P], part int, size blockSize, kind partition, candidate vector) int {
	h, mb := a.coder, &a.coder.mb
	index := a.lists[0].parts8x8[part].index
	mb.partition = part8x8
	cost := a.costOfReference(0, index) + a.lambda*int(partitionP[kind])
	candidates := [1]vector{candidate}
	for i := range parts {
		m := &parts[i]
		block := 4*part + i*4/len(parts)
		if size == size4x8 {
			block = 4*part + i
		}
		a.loadBlock(m, size, 4*blockX[block], 4*blockY[block])
		a.loadReference(m, 0, index)
		m.predicted = h.predictVector(0, block, blockWidths[size]/4)
		h.search(m, candidates[:toInt(i == 0)], nil)
		a.setVector(0, blockX[block], blockY[block], blockWidths[size]/4, blockHeights[size]/4, m.vector)
		cost += m.cost
	}
	if mb.chromaMotion && h.chromaFormat() != chroma444 {
		cost += a.comparePartsChroma(parts, part)
	}
	return cost
}

// searchP4x4, searchP8x4 and searchP4x8 divide an 8x8 block in a P slice.
//
// Parameters:
//   - part: the index of the block.
func (a *analysis[P]) searchP4x4(part int) {
	l := &a.lists[0]
	l.cost4x4[part] = a.searchSmallP(l.parts4x4[part][:], part, size4x4, partL04x4, l.parts8x8[part].vector)
}

func (a *analysis[P]) searchP8x4(part int) {
	l := &a.lists[0]
	l.cost8x4[part] = a.searchSmallP(l.parts8x4[part][:], part, size8x4, partL08x4, l.parts4x4[part][0].vector)
}

func (a *analysis[P]) searchP4x8(part int) {
	l := &a.lists[0]
	l.cost4x8[part] = a.searchSmallP(l.parts4x8[part][:], part, size4x8, partL04x8, l.parts4x4[part][0].vector)
}
