// The decision about macroblocks in B slices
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

// searchPair has the two searches for a block that uses both lists.
type searchPair[P sample] [2]*motion[P]

// vectors returns the vectors of the two searches.
func (s searchPair[P]) vectors() [2]vector { return [2]vector{s[0].vector, s[1].vector} }

// fixedCost returns the cost of the vectors and of the reference pictures.
func (s searchPair[P]) fixedCost() int {
	return s[0].vectorCost + s[1].vectorCost + s[0].referenceCost + s[1].referenceCost
}

// comparePair compares the mean of two predictions with the source.
//
// Parameters:
//   - pair: the searches.
//   - vectors: the vectors.
func (a *analysis[P]) comparePair(pair searchPair[P], vectors [2]vector) int {
	return a.comparePairPlane(pair, vectors, 0)
}

// comparePairPlane does the comparison of [analysis.comparePair] for one plane that has the size of the luma.
//
// Parameters:
//   - pair, vectors: refer to [analysis.comparePair].
//   - plane: the plane.
func (a *analysis[P]) comparePairPlane(pair searchPair[P], vectors [2]vector, plane int) int {
	h, size := a.coder, pair[0].size
	var buffers [2][16 * 16]P
	var pix [2][]P
	var strides [2]int
	for list, m := range pair {
		v := vectors[list]
		pix[list], strides[list] = h.k.getLuma(
			buffers[list][:], 16, &m.references[plane], int(v[0])+4*m.x, int(v[1])+4*m.y, blockWidths[size], blockHeights[size], &noWeight,
		)
	}
	h.k.average(buffers[0][:], 16, pix[0], strides[0], pix[1], strides[1], size, a.pairWeight(pair))
	return h.compare[size](h.mb.source(plane, pair[0].sourceAt[plane]), sourceStride, buffers[0][:], 16)
}

// pairWeight returns the weight of the first prediction.
//
// Parameters:
//   - pair: the searches.
func (a *analysis[P]) pairWeight(pair searchPair[P]) int {
	return int(a.coder.mb.biweights[pair[0].index][pair[1].index])
}

// comparePairChroma compares the mean of two predictions of the chroma with the source.
//
// Parameters: refer to [analysis.comparePair].
func (a *analysis[P]) comparePairChroma(pair searchPair[P], vectors [2]vector) (cost int) {
	h := a.coder
	if h.chromaFormat() == chroma444 {
		return a.comparePairPlane(pair, vectors, 1) + a.comparePairPlane(pair, vectors, 2)
	}
	size := h.chromaSizes[pair[0].size]
	var buffers [2][16 * 16]P
	for list, m := range pair {
		v := vectors[list]
		h.moveChroma(
			buffers[list][:], buffers[list][8:], 16, &m.references[1], m.index, int(v[0])+4*m.x, int(v[1])+4*m.y,
			blockWidths[m.size]/2, blockHeights[m.size]>>h.chromaShiftY,
		)
	}
	for plane := range 2 {
		pix := buffers[0][8*plane:]
		h.k.average(pix, 16, pix, 16, buffers[1][8*plane:], 16, size, a.pairWeight(pair))
		cost += h.compare[size](h.mb.source(1+plane, pair[0].sourceAt[1]), sourceStride, pix, 16)
	}
	return cost
}

// measureDirect calculates the cost of the predicted vectors. The output must have the prediction.
func (a *analysis[P]) measureDirect() {
	h, mb := a.coder, &a.coder.mb
	a.costDirect = a.lambda * int(typeBitsB[typeBDirect])
	if h.param.Analysis.Inter&PartitionB8x8 == 0 {
		a.costDirect += h.compareOutput(h.compare, size16x16, 0, 0, 0)
		if mb.chromaMotion {
			a.costDirect += h.compareChroma(size16x16, 0, 0)
		}
		return
	}
	for i := range a.costDirect8x8 {
		x, y := i&1*8, i>>1*8
		cost := h.compareOutput(h.compare, size8x8, 0, x, y)
		if mb.chromaMotion {
			cost += h.compareChroma(size8x8, x, y)
		}
		a.costDirect += cost
		a.costDirect8x8[i] = cost + a.lambda*int(partitionBits[partDirect8x8])
	}
}

// searchReferenceB finds the vector of a macroblock in a B slice for one reference picture.
//
// Parameters:
//   - m: the search.
//   - list, index: the reference picture.
//   - threshold: refer to [coder.search].
func (a *analysis[P]) searchReferenceB(m *motion[P], list, index int, threshold *int) {
	h, l := a.coder, &a.lists[list]
	m.referenceCost = a.costOfReference(list, index)
	a.loadReference(m, list, index)
	m.predicted = h.predictVector16(list, index)
	var candidates [9]vector
	count := h.vectorCandidates(list, index, &candidates)
	h.search(m, candidates[:count], threshold)
	m.cost += m.referenceCost
	if m.cost < l.whole.cost {
		l.whole = *m
	}
	l.candidates[index][0], h.mb.vectors16[list][index][h.mb.at+1] = m.vector, m.vector
}

// searchB16x16 finds the vectors for a macroblock in a B slice. It can select a skipped macroblock.
func (a *analysis[P]) searchB16x16() {
	mb := &a.coder.mb
	limits := [2]int{math.MaxInt32, math.MaxInt32}
	var thresholds [2]*int
	for list := range 2 {
		if a.earlyStop && mb.pic.referenceCounts[list] > 1 {
			thresholds[list] = &limits[list]
		}
		a.lists[list].whole.cost = math.MaxInt32
	}
	var m motion[P]
	a.loadBlock(&m, size16x16, 0, 0)

	// The macroblock is possibly skipped if the vectors for the first picture of each list are the predicted vectors. The search
	// for the other pictures of list 1 comes last.
	skip := a.trySkip
	first := [2]int{0, 0}
	if skip {
		first[1] = 1
		for list := 1; list >= 0 && skip; list-- {
			first[list] = 1
			a.searchReferenceB(&m, list, 0, thresholds[list])
			skip = distance(a.lists[list].whole.vector, mb.cache.directVectors[list][0]) <= 1
		}
		if skip {
			mb.kind = typeBSkip // The caller knows that the macroblock has no levels.
			a.updateCache()
			return
		}
	}
	order := [2]int{1, 0}
	if first[0] == 1 {
		order = [2]int{0, 1}
	}
	for _, list := range order {
		for i := first[list]; i < mb.pic.referenceCounts[list]; i++ {
			a.searchReferenceB(&m, list, i, thresholds[list])
		}
	}
	a.measurePair16x16()
}

// measurePair16x16 calculates the cost of a macroblock that uses both lists.
func (a *analysis[P]) measurePair16x16() {
	mb := &a.coder.mb
	pair := searchPair[P]{&a.lists[0].pair, &a.lists[1].pair}
	for list, m := range pair {
		*m = a.lists[list].whole
	}
	referenceCosts := a.costOfReference(0, pair[0].index) + a.costOfReference(1, pair[1].index)
	vectors := pair.vectors()
	a.costPair = a.comparePair(pair, vectors) + referenceCosts + pair[0].vectorCost + pair[1].vectorCost
	if mb.chromaMotion {
		a.costPair += a.comparePairChroma(pair, vectors)
	}
	// The vector zero prevents incorrect vectors when the brightness changes.
	if vectors != ([2]vector{}) {
		cost0, cost1 := pair[0].costOf(0, 0), pair[1].costOf(0, 0)
		cost := a.comparePair(pair, [2]vector{}) + referenceCosts + cost0 + cost1
		if mb.chromaMotion && cost < a.costPair {
			cost += a.comparePairChroma(pair, [2]vector{})
		}
		if cost < a.costPair {
			pair[0].vector, pair[1].vector = vector{}, vector{}
			pair[0].vectorCost, pair[1].vectorCost = cost0, cost1
			a.costPair = cost
		}
	}
	a.costPair += a.lambda * int(typeBitsB[typeBBiBi])
	a.lists[0].whole.cost += a.lambda * int(typeBitsB[typeBL0L0])
	a.lists[1].whole.cost += a.lambda * int(typeBitsB[typeBL1L1])
}

// storePair puts the vectors of a block in the cache.
//
// Parameters:
//   - pair: the searches.
//   - part: tells which lists the block uses.
//   - differences: set the differences from the predicted vectors to zero for a list that the block does not use.
func (a *analysis[P]) storePair(pair searchPair[P], part partition, differences bool) {
	for list, m := range pair {
		if partitionUsesList[list][part] {
			a.store(list, m)
			continue
		}
		x, y, width, height := m.x/4, m.y/4, blockWidths[m.size]/4, blockHeights[m.size]/4
		a.setReference(list, x, y, width, height, -1)
		a.setVector(list, x, y, width, height, vector{})
		if differences {
			setRectangle(&a.coder.mb.cache.differences[list], x, y, width, height, [2]uint8{})
		}
	}
}

// storeDirect8x8 puts the predicted vectors of a block of 8x8 pixels in the cache.
//
// Parameters:
//   - part: the index of the block.
func (a *analysis[P]) storeDirect8x8(part int) {
	c := &a.coder.mb.cache
	for list := range 2 {
		a.setReference(list, part&1*2, part>>1*2, 2, 2, int(c.directReferences[list][part]))
		a.setVector(list, part&1*2, part>>1*2, 2, 2, c.directVectors[list][part])
	}
}

// storePart8x8 puts the vectors of a block of 8x8 pixels in a B slice in the cache.
//
// Parameters:
//   - part: the index of the block.
//   - differences: refer to [analysis.storePair].
func (a *analysis[P]) storePart8x8(part int, differences bool) {
	mb := &a.coder.mb
	kind := mb.subPartitions[part]
	if kind != partDirect8x8 {
		a.storePair(searchPair[P]{&a.lists[0].parts8x8[part], &a.lists[1].parts8x8[part]}, kind, differences)
		return
	}
	a.storeDirect8x8(part)
	if differences {
		x, y := part&1*2, part>>1*2
		setRectangle(&mb.cache.differences[0], x, y, 2, 2, [2]uint8{})
		setRectangle(&mb.cache.differences[1], x, y, 2, 2, [2]uint8{})
		setRectangle(&mb.cache.skip, x, y, 2, 2, true)
	}
}

// lastReference returns the last reference picture that the blocks of 8x8 pixels in a B slice can use.
//
// Parameters:
//   - list: the list.
func (a *analysis[P]) lastReference(list int) int {
	mb := &a.coder.mb
	most := mb.pic.referenceCounts[list] - 1
	if most > 0 && a.lists[list].whole.index == 0 && mb.typeTop > 0 && mb.typeLeft[0] > 0 {
		most = 0
		for _, at := range [6]int{-8 - 1, -8, -8 + 2, -8 + 4, -1, 2*8 - 1} {
			most = max(most, int(mb.cache.reference[list][cacheStart+at]))
		}
	}
	return most
}

// searchB8x8 finds the vectors for the blocks of 8x8 pixels in a B slice.
//
// Parameters:
//   - mixed: each block can have its own reference pictures.
func (a *analysis[P]) searchB8x8(mixed bool) {
	h, mb := a.coder, &a.coder.mb
	var first, last [2]int
	for list := range 2 {
		if mixed {
			last[list] = a.lastReference(list)
		} else {
			index := a.lists[list].whole.index
			first[list], last[list] = index, index
		}
	}
	mb.partition = part8x8
	a.costPair8x8 = a.lambda * int(typeBitsB[typeB8x8])
	var m motion[P]
	for part := range 4 {
		x, y := part&1*8, part>>1*8
		var pair searchPair[P]
		a.loadBlock(&m, size8x8, x, y)
		for list := range 2 {
			l := &a.lists[list]
			best := &l.parts8x8[part]
			pair[list] = best
			best.cost = math.MaxInt32
			for i := first[list]; i <= last[list]; i++ {
				m.referenceCost = a.costOfReference(list, i)
				a.loadReference(&m, list, i)
				a.setReference(list, x/4, y/4, 2, 2, i)
				m.predicted = h.predictVector(list, 4*part, 2)
				if mixed {
					h.search(&m, l.candidates[i][:part+1], nil)
				} else {
					h.search(&m, []vector{l.whole.vector}, nil)
				}
				m.cost += m.referenceCost
				if m.cost < best.cost {
					*best = m
				}
				l.candidates[i][part+1] = m.vector
			}
			a.satd8x8[list][part] = best.cost - (best.vectorCost + best.referenceCost)
		}
		vectors := pair.vectors()
		a.satd8x8[2][part] = a.comparePair(pair, vectors)
		if mb.chromaMotion {
			a.satd8x8[2][part] += a.comparePairChroma(pair, vectors)
		}
		pair[0].cost += a.lambda * int(partitionBits[partL08x8])
		pair[1].cost += a.lambda * int(partitionBits[partL18x8])

		cost, kind := pair[0].cost, partL08x8
		if v := pair[1].cost; v < cost {
			cost, kind = v, partL18x8
		}
		if v := a.satd8x8[2][part] + pair.fixedCost() + a.lambda*int(partitionBits[partBi8x8]); v < cost {
			cost, kind = v, partBi8x8
		}
		if v := a.costDirect8x8[part]; v < cost {
			cost, kind = v, partDirect8x8
		}
		mb.subPartitions[part] = kind
		a.costPair8x8 += cost
		a.storePart8x8(part, false)
	}
}

// searchHalvesB finds the vectors for the two parts of a macroblock in a B slice.
//
// Parameters:
//   - shape: the parts.
//   - parts: the results for each list and part.
//   - lists: gets the lists that each part uses.
//   - estimate: the estimated cost of the second part.
//   - bestCost: the best cost of the other types.
//
// The results are the cost and the type of the macroblock. The type is not valid if the function stops early.
func (a *analysis[P]) searchHalvesB(
	shape *halves, parts [2]*[2]motion[P], lists *[2]partition, estimate, bestCost int,
) (total int, kind macroblockType) {
	h, mb := a.coder, &a.coder.mb
	mb.partition = shape.partition
	width, height := blockWidths[shape.size]/4, blockHeights[shape.size]/4
	var m motion[P]
	for i := range 2 {
		first := i * shape.next
		second := first + shape.other
		x, y := first&1*8, first>>1*8
		a.loadBlock(&m, shape.size, x, y)
		pair := searchPair[P]{&parts[0][i], &parts[1][i]}
		for list, best := range pair {
			l := &a.lists[list]
			indexes := [2]int{l.parts8x8[first].index, l.parts8x8[second].index}
			best.cost = math.MaxInt32
			for _, index := range indexes[:1+toInt(indexes[0] != indexes[1])] {
				m.referenceCost = a.costOfReference(list, index)
				a.loadReference(&m, list, index)
				all := &l.candidates[index]
				candidates := [3]vector{all[0], all[first+1], all[second+1]}
				a.setReference(list, x/4, y/4, width, height, index)
				m.predicted = h.predictVector(list, 4*first, width)
				h.search(&m, candidates[:], nil)
				m.cost += m.referenceCost
				if m.cost < best.cost {
					*best = m
				}
			}
		}
		vectors := pair.vectors()
		both := a.comparePair(pair, vectors) + pair.fixedCost()
		if mb.chromaMotion {
			both += a.comparePairChroma(pair, vectors)
		}
		cost := pair[0].cost
		lists[i] = partL08x8
		if v := pair[1].cost; v < cost {
			cost, lists[i] = v, partL18x8
		}
		if both+a.lambda < cost {
			cost, lists[i] = both, partBi8x8
		}
		total += cost
		if a.earlyStop && i == 0 && cost+estimate > bestCost*(16+toInt(a.exact > 0)+toInt(mb.psyRD != 0))/16 {
			return mostCost, 0
		}
		a.storePair(pair, lists[i], false)
	}
	kind = typeBL0L0 + macroblockType(lists[0]>>2)*3 + macroblockType(lists[1]>>2)
	return total + a.lambda*int(typeBits16x8[kind]), kind
}

// refinePairs improves the vectors of all blocks that use both lists.
func (a *analysis[P]) refinePairs() {
	h, mb, l := a.coder, &a.coder.mb, &a.lists
	refine := func(first, second *motion[P]) {
		pair := [2]*motion[P]{first, second}
		h.refinePair(pair, a.pairWeight(pair), 0, 0)
	}
	if mb.kind.intra() {
		return
	}
	switch mb.partition {
	case part16x16:
		if mb.kind == typeBBiBi {
			refine(&l[0].pair, &l[1].pair)
		}
	case part16x8:
		for i, part := range a.partitions16x8 {
			if part == partBi8x8 {
				refine(&l[0].parts16x8[i], &l[1].parts16x8[i])
			}
		}
	case part8x16:
		for i, part := range a.partitions8x16 {
			if part == partBi8x8 {
				refine(&l[0].parts8x16[i], &l[1].parts8x16[i])
			}
		}
	case part8x8:
		for i, part := range mb.subPartitions {
			if part == partBi8x8 {
				refine(&l[0].parts8x8[i], &l[1].parts8x8[i])
			}
		}
	}
}
