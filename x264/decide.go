// The decision about macroblocks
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

// choice is the best type of a macroblock.
type choice struct {
	cost      int
	kind      macroblockType
	partition partition
}

// try selects a different type if its cost is smaller.
//
// Parameters:
//   - cost: the cost.
//   - kind, partition: the type.
func (c *choice) try(cost int, kind macroblockType, partition partition) {
	if cost < c.cost {
		*c = choice{cost, kind, partition}
	}
}

// tryIntra selects an intra type if its cost is smaller.
//
// Parameters:
//   - cost16, cost8, cost4: the costs for the sizes of the blocks.
//   - costPCM: the cost of a macroblock without compression.
func (c *choice) tryIntra(cost16, cost8, cost4, costPCM int) {
	c.try(cost16, typeI16x16, c.partition)
	c.try(cost8, typeI8x8, c.partition)
	c.try(cost4, typeI4x4, c.partition)
	c.try(costPCM, typeIPCM, c.partition)
}

// decideMacroblock selects the type, the modes, the vectors and the quantizer of the macroblock.
func (h *coder[P]) decideMacroblock() {
	a, mb := h.decision, &h.mb
	mb.quantizer = h.macroblockQuantizer()
	// A small change of the quantizer is not worth its bits. The search for the best quantizer does not need this.
	if h.param.Rate.AQ != AQNone && h.param.Analysis.Subpixel < 10 && abs(mb.quantizer-mb.lastQuantizer) == 1 {
		mb.quantizer = mb.lastQuantizer
	}
	if h.param.Analysis.Hints {
		h.output.effectiveQuantizers[mb.at] = uint8(mb.quantizer)
	}
	a.init(mb.quantizer)
	complete := false
	switch h.header.kind {
	case sliceI:
		a.decideI()
	case sliceP:
		complete = a.decideP()
	case sliceB:
		complete = a.decideB()
	}
	if !complete {
		a.finish()
	}
}

// decideI selects an intra type.
func (a *analysis[P]) decideI() {
	if a.exact > 0 {
		a.initDetail(a.exact >= 2)
	}
	a.decideIntra(mostCost)
	if a.exact > 0 {
		a.measureIntra(mostCost)
	}
	best := choice{cost: a.cost16, kind: typeI16x16}
	best.try(a.cost4, typeI4x4, 0)
	best.try(a.cost8, typeI8x8, 0)
	mb := &a.coder.mb
	mb.kind = best.kind
	if a.costPCM < best.cost {
		mb.kind = typeIPCM
	} else if a.exact >= 2 {
		a.refineIntra()
	}
}

// decideRefresh selects an intra type for a macroblock of an intra refresh. These macroblocks have a smaller quantizer.
func (a *analysis[P]) decideRefresh() {
	mb := &a.coder.mb
	a.setQuantizer(max(mb.quantizer-mb.intraOffset, a.param.Rate.QuantizerMin))
	a.decideI()
}

// clearVectors stores the vector zero for the 16x16 blocks of the macroblock. The next macroblocks use it for their searches.
//
// Parameters:
//   - list: the list.
//   - first: the first reference picture.
func (a *analysis[P]) clearVectors(list, first int) {
	mb := &a.coder.mb
	for i := first; i < mb.pic.referenceCounts[list]; i++ {
		mb.vectors16[list][i][mb.at+1] = vector{}
	}
}

// outside tells if a frame macroblock is below the picture. This occurs only if the picture has pairs of macroblocks.
func (a *analysis[P]) outside() bool {
	return !a.coder.mb.interlaced && a.coder.mb.y*16 >= a.param.Height
}

// useHint uses the information of the program that the macroblock did not change. It returns false if the encoder must search.
func (a *analysis[P]) useHint() bool {
	h, mb, f := a.coder, &a.coder.mb, a.coder.output
	if f.info == nil || f.info[mb.at]&MacroblockConstant == 0 {
		return false
	}
	r := h.references[0][0]
	if h.header.mbaff || f.index-r.index != 1 || h.header.weighted || int(r.effectiveQuantizers[mb.at]) > mb.quantizer {
		if h.param.Analysis.UpdateHints {
			f.info[mb.at] &^= MacroblockConstant
		}
		return false
	}
	mb.partition = part16x16
	mb.kind = typePSkip
	if mb.cache.skipVector != (vector{}) {
		mb.kind = typePL0
		a.lists[0].whole.index, a.lists[0].whole.vector = 0, vector{}
	}
	return true
}

// decideP selects the type of a macroblock in a P slice. It returns true if the decision is complete.
func (a *analysis[P]) decideP() bool {
	h, mb := a.coder, &a.coder.mb
	a.trySkip = false
	skip := false
	if a.forceIntra {
		if !h.param.Analysis.Psy {
			a.decideRefresh()
			return false
		}
	} else {
		if a.useHint() {
			a.clearVectors(0, 0)
			return false
		}
		// The rows of the reference picture are possibly not complete.
		valid := h.frameThreads <= 1 || int(mb.cache.skipVector[1]) <= mb.searchMax[1]
		if a.outside() && valid {
			skip = true
		} else if h.param.Analysis.FastSkip && valid {
			if h.param.Analysis.Subpixel >= 3 {
				a.trySkip = true
			} else if mb.typeLeft[0] == typePSkip || mb.typeTop == typePSkip || mb.typeTopLeft == typePSkip || mb.typeTopRight == typePSkip {
				skip = h.canSkip(false)
			}
		}
	}
	if skip {
		mb.kind, mb.partition = typePSkip, part16x16
		a.clearVectors(0, 0)
		return false
	}

	a.loadCosts()
	a.searchP16x16()
	if mb.kind == typePSkip {
		a.clearVectors(0, 1)
		return true
	}
	best := a.searchP()
	mb.partition = best.partition
	if a.exact == 0 && mb.subpixel != 0 {
		best.cost = a.refineP(best.partition)
	}
	costInter := best.cost
	a.decideIntraWithChroma(costInter)
	if a.exact > 0 {
		best = a.measureP(min(costInter, a.cost16, a.cost8, a.cost4))
		mb.kind, mb.partition = best.kind, best.partition
		if best.cost < mostCost {
			a.measureTransform(&costInter, &best.cost)
		}
		a.measureIntra(costInter*5/4 + 1)
	}
	best.tryIntra(a.cost16, a.cost8, a.cost4, a.costPCM)
	mb.kind = best.kind
	if a.forceIntra && !best.kind.intra() {
		a.hideRefresh()
		return false
	}
	if a.exact >= 2 && best.kind != typeIPCM {
		if best.kind.intra() {
			a.refineIntra()
		} else {
			a.refineExactP(&best)
		}
	}
	return false
}

// hideRefresh encodes a macroblock of an intra refresh as an inter macroblock, and then encodes the result as an intra
// macroblock. Thus the macroblock looks like its neighbors.
func (a *analysis[P]) hideRefresh() {
	h, mb := a.coder, &a.coder.mb
	a.updateCache()
	h.encodeMacroblock()
	for plane := range h.lumaPlanes() {
		h.k.copy(mb.source(plane, 0), sourceStride, mb.output(plane, 0), outputStride, 16, 16)
	}
	if h.hasSmallChroma() {
		for plane := 1; plane < 3; plane++ {
			h.k.copy(mb.source(plane, 0), sourceStride, mb.output(plane, 0), outputStride, 8, 16>>h.chromaShiftY)
		}
	}
	a.decideRefresh()
}

// decideIntraWithChroma compares the intra types with the best inter type.
//
// Parameters:
//   - costInter: the cost of the best inter type.
func (a *analysis[P]) decideIntraWithChroma(costInter int) {
	if !a.coder.mb.chromaMotion {
		a.decideIntra(costInter)
		return
	}
	if a.chromaFormat() == chroma444 {
		a.decideIntra(costInter)
		a.decideChroma()
	} else {
		a.decideChroma()
		a.decideIntra(costInter - a.costChroma)
	}
	a.cost16 += a.costChroma
	a.cost8 += a.costChroma
	a.cost4 += a.costChroma
}

// meanCost returns the mean cost of the vectors and the reference pictures of two blocks.
//
// Parameters:
//   - a, b: the searches.
func meanCost[P sample](a, b *motion[P]) int {
	return (a.vectorCost + a.referenceCost + b.vectorCost + b.referenceCost + 1) >> 1
}

// searchP finds the best type of an inter macroblock in a P slice after the search for the complete macroblock.
func (a *analysis[P]) searchP() choice {
	l := &a.lists[0]
	flags := a.param.Analysis.Inter
	best := choice{l.whole.cost, typePL0, part16x16}
	if flags&PartitionP8x8 == 0 {
		return best
	}
	if a.param.Analysis.MixedReferences {
		a.searchP8x8Mixed()
	} else {
		a.searchP8x8()
	}
	parts := &l.parts8x8
	if !a.earlyStop || l.cost8x8 < l.whole.cost {
		best = choice{l.cost8x8, typeP8x8, part8x8}
		if flags&PartitionP4x4 != 0 {
			for i := range 4 {
				best.cost += a.searchSmall(i)
			}
			l.cost8x8 = best.cost
		}
	}
	if !a.earlyStop || l.cost8x8 < l.whole.cost+parts[1].vectorCost+parts[2].vectorCost {
		satd := &a.satd8x8[0]
		a.estimate16x8[1] = satd[2] + satd[3] + meanCost(&parts[2], &parts[3])
		l.cost16x8 = a.searchHalvesP(&halves16x8, &l.parts16x8, a.estimate16x8[1], best.cost)
		best.try(l.cost16x8, typePL0, part16x8)
		a.estimate8x16[1] = satd[1] + satd[3] + meanCost(&parts[1], &parts[3])
		l.cost8x16 = a.searchHalvesP(&halves8x16, &l.parts8x16, a.estimate8x16[1], best.cost)
		best.try(l.cost8x16, typePL0, part8x16)
	}
	return best
}

// searchSmall selects the parts of an 8x8 block in a P slice. It returns the change of the cost.
//
// Parameters:
//   - part: the index of the block.
func (a *analysis[P]) searchSmall(part int) (change int) {
	mb, l := &a.coder.mb, &a.lists[0]
	a.searchP4x4(part)
	small, old := &l.parts4x4[part], l.parts8x8[part].cost
	if !a.earlyStop || l.cost4x4[part] < old+small[1].vectorCost+small[2].vectorCost {
		best := choice{l.cost4x4[part], 0, partL04x4}
		a.searchP8x4(part)
		best.try(l.cost8x4[part], 0, partL08x4)
		a.searchP4x8(part)
		best.try(l.cost4x8[part], 0, partL04x8)
		mb.subPartitions[part] = best.partition
		change = best.cost - old
	}
	a.storeSmall(part)
	return change
}

// smallParts returns the searches for the parts of an 8x8 block in a P slice.
//
// Parameters:
//   - part: the index of the block.
func (a *analysis[P]) smallParts(part int) []motion[P] {
	l := &a.lists[0]
	switch a.coder.mb.subPartitions[part] {
	case partL04x4:
		return l.parts4x4[part][:]
	case partL08x4:
		return l.parts8x4[part][:]
	case partL04x8:
		return l.parts4x8[part][:]
	}
	return l.parts8x8[part : part+1]
}

// storeSmall puts the vectors of an 8x8 block in a P slice in the cache.
//
// Parameters:
//   - part: the index of the block.
func (a *analysis[P]) storeSmall(part int) {
	parts := a.smallParts(part)
	for i := range parts {
		m := &parts[i]
		a.setVector(0, m.x/4, m.y/4, blockWidths[m.size]/4, blockHeights[m.size]/4, m.vector)
	}
}

// refineP improves the vectors of an inter macroblock in a P slice. It returns the cost.
//
// Parameters:
//   - part: the partition.
func (a *analysis[P]) refineP(part partition) (cost int) {
	l := &a.lists[0]
	refine := func(list []motion[P]) {
		for i := range list {
			a.coder.refine(&list[i])
			cost += list[i].cost
		}
	}
	switch part {
	case part16x16:
		a.coder.refine(&l.whole)
		cost = l.whole.cost
	case part16x8:
		refine(l.parts16x8[:])
	case part8x16:
		refine(l.parts8x16[:])
	default:
		for i := range 4 {
			refine(a.smallParts(i))
		}
	}
	return cost
}

// measureP calculates the real costs of the inter types in a P slice, and returns the best type.
//
// Parameters:
//   - cost: the best cost of the comparisons.
func (a *analysis[P]) measureP(cost int) choice {
	h, mb, l := a.coder, &a.coder.mb, &a.lists[0]
	limit := mostCost
	if a.earlyStop {
		limit = cost*5/4 + 1
	}
	mb.kind = typePL0
	measure := func(part partition, cost *int) {
		mb.partition = part
		a.updateCache()
		*cost = h.macroblockCost(a.lambda2)
	}
	if l.exact16x16 == mostCost && (!a.earlyStop || l.whole.cost <= cost*3/2) {
		measure(part16x16, &l.exact16x16)
	}
	for _, v := range [2]struct {
		cost *int
		part partition
	}{{&l.cost16x8, part16x8}, {&l.cost8x16, part8x16}} {
		if *v.cost < limit {
			measure(v.part, v.cost)
		} else {
			*v.cost = mostCost
		}
	}
	if l.cost8x8 < limit {
		mb.kind = typeP8x8
		if h.param.Analysis.Inter&PartitionP4x4 != 0 {
			mb.partition = part8x8
			for i := range 4 {
				a.setReference(0, i&1*2, i>>1*2, 2, 2, l.parts8x8[i].index)
			}
			for i := range 4 {
				a.measureSmall(i)
			}
			l.cost8x8 = h.macroblockCost(a.lambda2)
		} else {
			measure(part8x8, &l.cost8x8)
		}
	} else {
		l.cost8x8 = mostCost
	}
	best := choice{l.exact16x16, typePL0, part16x16}
	best.try(l.cost16x8, typePL0, part16x8)
	best.try(l.cost8x16, typePL0, part8x16)
	best.try(l.cost8x8, typeP8x8, part8x8)
	return best
}

// measureSmall selects the parts of an 8x8 block in a P slice with their real costs.
//
// Parameters:
//   - part: the index of the block.
func (a *analysis[P]) measureSmall(part int) {
	mb, l := &a.coder.mb, &a.lists[0]
	costs := [4]int{l.cost4x4[part], l.cost8x4[part], l.cost4x8[part], l.parts8x8[part].cost}
	limit := mostCost
	if a.earlyStop {
		limit = min(costs[0], costs[1], costs[2], costs[3]) * 5 / 4
	}
	best, bestKind := uint64(mostDistortion), partL08x8
	for kind := partL04x4; kind <= partL08x8; kind++ {
		if costs[kind] > limit {
			continue
		}
		mb.subPartitions[part] = kind
		a.storeSmall(part)
		if kind == bestKind {
			continue // This is the only type.
		}
		if cost := a.partCost(a.lambda2, part<<2, size8x8); cost < best {
			best, bestKind = cost, kind
		}
	}
	if mb.subPartitions[part] != bestKind {
		mb.subPartitions[part] = bestKind
		a.storeSmall(part)
	}
}

// measureTransform calculates the real cost of the macroblock with the other size of the transform.
//
// Parameters:
//   - satd: the cost of the comparison. It changes together with the real cost.
//   - cost: the real cost.
func (a *analysis[P]) measureTransform(satd, cost *int) {
	h, mb := a.coder, &a.coder.mb
	if !h.param.Analysis.Transform8x8 || !h.pps.transform8x8 {
		return
	}
	old := mb.subPartitions
	if mb.kind == typeP8x8 {
		mb.subPartitions = [4]partition{partL08x8, partL08x8, partL08x8, partL08x8}
	} else if !transformAllowed[mb.kind] {
		return
	}
	a.updateCache()
	mb.largeTransform = !mb.largeTransform
	other := h.macroblockCost(a.lambda2)
	if *cost >= other {
		if *cost > 0 {
			*satd = *satd * other / *cost
		}
		*cost = other
	} else {
		mb.largeTransform = !mb.largeTransform
		mb.subPartitions = old
	}
}

// refineExactP improves the vectors of the selected type in a P slice with their real costs.
//
// Parameters:
//   - best: the selected type.
func (a *analysis[P]) refineExactP(best *choice) {
	h, mb, l := a.coder, &a.coder.mb, &a.lists[0]
	halves := func(parts *[2]motion[P], next int) {
		mb.subPartitions = [4]partition{partL08x8, partL08x8, partL08x8, partL08x8}
		for i := range parts {
			m := &parts[i]
			a.setReference(0, m.x/4, m.y/4, blockWidths[m.size]/4, blockHeights[m.size]/4, m.index)
		}
		for i := range parts {
			h.refineExact(&parts[i], a.lambda2, i*next, 0)
		}
	}
	switch best.partition {
	case part16x16:
		a.setReference(0, 0, 0, 4, 4, l.whole.index)
		l.whole.cost = best.cost
		h.refineExact(&l.whole, a.lambda2, 0, 0)
	case part16x8:
		halves(&l.parts16x8, 8)
	case part8x16:
		halves(&l.parts8x16, 4)
	case part8x8:
		a.updateCache()
		for i := range 4 {
			parts := a.smallParts(i)
			for j := range parts {
				m := &parts[j]
				h.refineExact(m, a.lambda2, 4*i+m.x&4>>2+m.y&4>>1, 0)
			}
		}
	}
}

// testDirect predicts the vectors of a macroblock in a B slice, and finds if the macroblock can be a skipped macroblock. The first
// result is true if the encoder must skip the macroblock. The second result is the real cost of a skipped macroblock.
func (a *analysis[P]) testDirect() (skip bool, cost int) {
	h, mb := a.coder, &a.coder.mb
	cost = mostCost
	if mb.directWrite {
		// The encoder measures the two methods for the prediction, and selects one of them for the next pictures.
		for i := range 2 {
			changed := true
			h.header.directSpatial = !h.header.directSpatial
			if i > 0 && a.directAvailable {
				a.directAvailable = h.predictDirect(&changed)
			} else {
				a.directAvailable = h.predictDirect(nil)
			}
			if !a.directAvailable {
				skip = false
				continue
			}
			if changed {
				h.predictMotion()
				skip = h.canSkip(true)
			}
			h.stat.directScores[toInt(h.header.directSpatial)] += toInt(skip)
		}
	} else {
		a.directAvailable = h.predictDirect(nil)
	}
	a.trySkip = false
	if !a.directAvailable {
		return skip, cost
	}
	if !mb.directWrite {
		h.predictMotion()
	}
	switch {
	case a.outside():
		skip = true
	case a.exact > 0:
		cost = h.macroblockError()
		// A macroblock that is not skipped has a minimum of six bits.
		skip = cost <= scaleBits(6, a.lambda2)
		mb.skipMotion = skip
	case !mb.directWrite:
		a.trySkip = h.canSkip(true)
		if h.param.Analysis.Subpixel < 3 {
			skip = a.trySkip
		}
	}
	if skip {
		a.clearVectors(0, 0)
		a.clearVectors(1, 0)
	}
	return skip, cost
}

// decideB selects the type of a macroblock in a B slice. It returns true if the decision is complete.
func (a *analysis[P]) decideB() bool {
	h, mb, l := a.coder, &a.coder.mb, &a.lists
	if a.exact > 0 {
		a.initDetail(a.exact >= 2)
	}
	mb.kind = typeBSkip
	skip, costSkip := a.testDirect()
	if skip {
		return false
	}
	mb.skipMotion = false
	mb.kind = typeBDirect
	a.loadCosts()
	if a.directAvailable {
		a.measureDirect()
	}
	a.searchB16x16()
	if mb.kind == typeBSkip {
		a.clearVectors(0, 1)
		a.clearVectors(1, 1)
		return true
	}
	best := choice{l[0].whole.cost, typeBL0L0, part16x16}
	best.try(l[1].whole.cost, typeBL1L1, part16x16)
	best.try(a.costPair, typeBBiBi, part16x16)
	best.try(a.costDirect, typeBDirect, part16x16)
	if a.exact > 0 && a.earlyStop && a.costDirect <= best.cost*33/32 {
		a.measureB(best.cost)
		if costSkip < min(a.exactDirect, a.exactPair, l[0].exact16x16, l[1].exact16x16) {
			mb.kind = typeBSkip
			a.updateCache()
			return true
		}
	}
	if h.param.Analysis.Inter&PartitionB8x8 != 0 {
		a.searchPartsB(&best)
	}
	if a.exact == 0 && mb.subpixel != 0 {
		a.refineB(&best)
	}
	costInter := best.cost
	if a.exact > 0 {
		a.measureB(costInter)
		best = choice{costSkip, typeBSkip, part16x16}
		best.try(l[0].exact16x16, typeBL0L0, part16x16)
		best.try(l[1].exact16x16, typeBL1L1, part16x16)
		best.try(a.exactPair, typeBBiBi, part16x16)
		best.try(a.exactDirect, typeBDirect, part16x16)
		best.try(a.exactPair16x8, a.type16x8, part16x8)
		best.try(a.exactPair8x16, a.type8x16, part8x16)
		best.try(a.exactPair8x8, typeB8x8, part8x8)
		mb.kind, mb.partition = best.kind, best.partition
	}
	a.decideIntraWithChroma(costInter)
	if a.exact > 0 {
		a.measureTransform(&costInter, &best.cost)
		a.measureIntra(costInter*17/16 + 1)
	}
	best.tryIntra(a.cost16, a.cost8, a.cost4, a.costPCM)
	mb.kind, mb.partition = best.kind, best.partition
	if a.exact >= 2 && best.kind.intra() && best.kind != typeIPCM {
		a.refineIntra()
	}
	if mb.subpixel >= 5 {
		a.refinePairs()
	}
	if a.exact >= 2 && best.kind > typeBDirect && best.kind < typeBSkip {
		a.updateCache()
		a.refineExactB(&best)
	}
	return false
}

// estimateHalves estimates the cost of a macroblock with two parts from the costs of the blocks of 8x8 pixels.
//
// Parameters:
//   - shape: the parts.
//   - estimate: gets the costs of the parts. The second one includes the cost of the type.
func (a *analysis[P]) estimateHalves(shape *halves, estimate *[2]int) (total int) {
	kind := 0
	for i := range estimate {
		first := i * shape.next
		second := first + shape.other
		var fixed, satd [3]int
		for list := range 2 {
			parts := &a.lists[list].parts8x8
			fixed[list] = meanCost(&parts[first], &parts[second])
		}
		fixed[2] = fixed[0] + fixed[1]
		best := choice{cost: mostCost}
		for j := range satd {
			satd[j] = a.satd8x8[j][first] + a.satd8x8[j][second]
			best.try(satd[j]+fixed[j], macroblockType(j), 0)
		}
		estimate[i] = best.cost
		kind = 3*kind + int(best.kind)
	}
	estimate[1] += a.lambda * int(typeBits16x8[int(typeBL0L0)+kind])
	return estimate[0] + estimate[1]
}

// searchPartsB compares the types with smaller blocks in a B slice.
//
// Parameters:
//   - best: the best type. The function can change it.
func (a *analysis[P]) searchPartsB(best *choice) {
	a.searchB8x8(a.param.Analysis.MixedReferences)
	best.try(a.costPair8x8, typeB8x8, part8x8)
	total16x8 := a.estimateHalves(&halves16x8, &a.estimate16x8)
	total8x16 := a.estimateHalves(&halves8x16, &a.estimate8x16)
	l := &a.lists
	search16x8 := func() {
		if a.earlyStop && total16x8 >= best.cost {
			return
		}
		cost, kind := a.searchHalvesB(
			&halves16x8, [2]*[2]motion[P]{&l[0].parts16x8, &l[1].parts16x8}, &a.partitions16x8, a.estimate16x8[1], best.cost,
		)
		a.costPair16x8 = cost
		if cost < mostCost {
			a.type16x8 = kind
		}
		best.try(cost, a.type16x8, part16x8)
	}
	// The type with the smaller estimated cost comes first, because it can make the other search unnecessary.
	first := total16x8 < total8x16
	if first {
		search16x8()
	}
	if !a.earlyStop || total8x16 < best.cost {
		cost, kind := a.searchHalvesB(
			&halves8x16, [2]*[2]motion[P]{&l[0].parts8x16, &l[1].parts8x16}, &a.partitions8x16, a.estimate8x16[1], best.cost,
		)
		a.costPair8x16 = cost
		if cost < mostCost {
			a.type8x16 = kind
		}
		best.try(cost, a.type8x16, part8x16)
	}
	if !first {
		search16x8()
	}
}

// refineB improves the vectors of an inter macroblock in a B slice.
//
// Parameters:
//   - best: the type. The function changes its cost for some types.
func (a *analysis[P]) refineB(best *choice) {
	h, mb := a.coder, &a.coder.mb
	refine := func(list int, m *motion[P], part partition) {
		if partitionUsesList[list][part] {
			h.refine(m)
		}
	}
	for list := range a.lists {
		l := &a.lists[list]
		switch best.partition {
		case part16x16:
			kind := [2]macroblockType{typeBL0L0, typeBL1L1}[list]
			typeCost := a.lambda * int(typeBitsB[kind])
			l.whole.cost -= typeCost
			if best.kind == kind {
				h.refine(&l.whole)
				best.cost = l.whole.cost + typeCost
			} else if best.kind == typeBBiBi {
				h.refine(&l.pair)
			}
		case part16x8:
			refine(list, &l.parts16x8[0], a.partitions16x8[0])
			refine(list, &l.parts16x8[1], a.partitions16x8[1])
		case part8x16:
			refine(list, &l.parts8x16[0], a.partitions8x16[0])
			refine(list, &l.parts8x16[1], a.partitions8x16[1])
		case part8x8:
			for i, part := range mb.subPartitions {
				if part != partDirect8x8 && partitionUsesList[list][part] {
					l.parts8x8[i].cost -= a.lambda * int(partitionBits[[2]partition{partL08x8, partL18x8}[list]])
					h.refine(&l.parts8x8[i])
				}
			}
		}
	}
}

// measureB calculates the real costs of the inter types in a B slice.
//
// Parameters:
//   - cost: the best cost of the comparisons.
func (a *analysis[P]) measureB(cost int) {
	h, mb, l := a.coder, &a.coder.mb, &a.lists
	limit := mostCost
	if a.earlyStop {
		limit = cost*(17+toInt(mb.psyRD != 0))/16 + 1
	}
	if a.directAvailable && a.exactDirect == mostCost {
		// The output still has the prediction.
		mb.kind, mb.skipMotion = typeBDirect, true
		a.updateCache()
		a.exactDirect = h.macroblockCost(a.lambda2)
		mb.skipMotion = false
	}
	measure := func(cost int, exact *int, kind macroblockType, part partition) {
		mb.partition = part
		if cost < limit && *exact == mostCost {
			mb.kind = kind
			a.updateCache()
			*exact = h.macroblockCost(a.lambda2)
		}
	}
	measure(l[0].whole.cost, &l[0].exact16x16, typeBL0L0, part16x16)
	measure(l[1].whole.cost, &l[1].exact16x16, typeBL1L1, part16x16)
	measure(a.costPair, &a.exactPair, typeBBiBi, part16x16)
	if a.costPair8x8 < limit && a.exactPair8x8 == mostCost {
		measure(a.costPair8x8, &a.exactPair8x8, typeB8x8, part8x8)
		setRectangle(&mb.cache.skip, 0, 0, 4, 4, false)
	}
	measure(a.costPair16x8, &a.exactPair16x8, a.type16x8, part16x8)
	measure(a.costPair8x16, &a.exactPair8x16, a.type8x16, part8x16)
}

// refineExactB improves the vectors of the selected type in a B slice with their real costs.
//
// Parameters:
//   - best: the selected type.
func (a *analysis[P]) refineExactB(best *choice) {
	h, mb, l := a.coder, &a.coder.mb, &a.lists
	refine := func(first, second *motion[P], part partition, block int) {
		switch part {
		case partL08x8:
			h.refineExact(first, a.lambda2, 4*block, 0)
		case partL18x8:
			h.refineExact(second, a.lambda2, 4*block, 1)
		case partBi8x8:
			pair := [2]*motion[P]{first, second}
			h.refinePair(pair, a.pairWeight(pair), block, a.lambda2)
		}
	}
	switch best.partition {
	case part16x16:
		switch best.kind {
		case typeBL0L0:
			l[0].whole.cost = best.cost
			refine(&l[0].whole, nil, partL08x8, 0)
		case typeBL1L1:
			l[1].whole.cost = best.cost
			refine(nil, &l[1].whole, partL18x8, 0)
		case typeBBiBi:
			refine(&l[0].pair, &l[1].pair, partBi8x8, 0)
		}
	case part16x8:
		for i, part := range a.partitions16x8 {
			mb.subPartitions[2*i], mb.subPartitions[2*i+1] = part, part
			refine(&l[0].parts16x8[i], &l[1].parts16x8[i], part, 2*i)
		}
	case part8x16:
		for i, part := range a.partitions8x16 {
			mb.subPartitions[i], mb.subPartitions[i+2] = part, part
			refine(&l[0].parts8x16[i], &l[1].parts8x16[i], part, i)
		}
	case part8x8:
		for i := range 4 {
			refine(&l[0].parts8x8[i], &l[1].parts8x8[i], mb.subPartitions[i], i)
		}
	}
}

// finish does the last steps of the decision.
func (a *analysis[P]) finish() {
	h, mb := a.coder, &a.coder.mb
	a.updateCache()
	if a.exact >= 2 && mb.partition != part16x16 {
		// The last search possibly found the same vector for the two parts of the macroblock.
		list := -1
		switch mb.kind {
		case typePL0, typeBL0L0:
			list = 0
		case typeBL1L1:
			list = 1
		}
		if last := cacheIndex[12]; list >= 0 && mb.cache.vectors[list][cacheStart] == mb.cache.vectors[list][last] &&
			mb.cache.reference[list][cacheStart] == mb.cache.reference[list][last] {
			mb.partition = part16x16
		}
	}
	if a.exact == 0 {
		a.selectTransform()
	}
	if a.exact == 3 && !mb.kind.skip() {
		a.refineQuantizer()
	}
	p := &h.param.Analysis
	mb.trellis = p.Trellis
	mb.reduceNoise = mb.reduceNoise || p.NoiseReduction != 0 && !mb.kind.intra()
	if !mb.kind.skip() && mb.psyTrellis != 0 && p.Trellis == 1 {
		a.initSourceTransform(false)
	}
	if mb.trellis == 1 || mb.reduceNoise {
		mb.skipIntra = 0
	}
}

// selectTransform selects the size of the transform from the comparisons.
func (a *analysis[P]) selectTransform() {
	h, mb := a.coder, &a.coder.mb
	if !h.transform8x8Allowed() || !h.param.Analysis.Transform8x8 || mb.lossless {
		return
	}
	h.predictMotion()
	small, large := 0, 0
	for plane := range pick(mb.chromaMotion, h.lumaPlanes(), 1) {
		large += h.compareOutput(&h.k.sa8d, size16x16, plane, 0, 0)
		small += h.compareOutput(&h.k.satd, size16x16, plane, 0, 0)
	}
	mb.largeTransform = large < small
	mb.skipMotion = true
}

// refineQuantizer finds the quantizer with the best real cost.
func (a *analysis[P]) refineQuantizer() {
	h, mb := a.coder, &a.coder.mb
	limit := maxQuantizerSpec[P]()
	least, most := h.param.Rate.QuantizerMin, min(h.param.Rate.QuantizerMax, limit)
	original := mb.quantizer
	measure := func(q int) int {
		mb.quantizer, mb.chromaQuantizer = q, int(h.chromaQuantizer[q])
		return h.macroblockCost(a.lambda2)
	}
	originalCost := h.macroblockCost(a.lambda2)
	best, bestCost := original, originalCost
	empty := mb.patterns[mb.at] == 0
	triedLast := false
	// A larger quantizer is not better if the macroblock has no levels.
	for direction := pick(empty, -1, 1); direction >= -1; direction -= 2 {
		// The cost is not a smooth function of the quantizer, thus the search permits some failures.
		permitted := toInt(mb.psyRD != 0)
		if mb.lastQuantizer < original && direction == -1 || mb.lastQuantizer > original && direction == 1 {
			permitted++
		}
		failures, previous := 0, originalCost
		known, knownCost := -1, mostCost
		if direction == -1 && empty {
			// The quantizers that are a little smaller probably also give no levels.
			known = max(original-permitted-1, min(least, limit))
			knownCost = measure(known)
			if mb.patterns[mb.at] == 0 {
				triedLast = triedLast || mb.lastQuantizer > known
				break
			}
		}
		for q := original + direction; q >= least && q <= most; q += direction {
			triedLast = triedLast || mb.lastQuantizer == q
			cost := knownCost
			if q != known {
				if cost = measure(q); cost < bestCost {
					best, bestCost = q, cost
				}
			}
			if cost < previous {
				failures = 0
			} else {
				failures++
			}
			previous = cost
			if failures > permitted || direction == 1 && mb.patterns[mb.at] == 0 {
				break
			}
		}
	}
	if !triedLast {
		if cost := measure(mb.lastQuantizer); cost < bestCost {
			best, bestCost = mb.lastQuantizer, cost
		}
	}
	mb.quantizer, mb.chromaQuantizer = best, int(h.chromaQuantizer[best])
	if best != original && h.param.Analysis.Transform8x8 && h.transform8x8Allowed() {
		mb.largeTransform = !mb.largeTransform
		if h.macroblockCost(a.lambda2) > bestCost {
			mb.largeTransform = !mb.largeTransform
		}
	}
}

// updateCache puts the modes or the vectors of the current type in the cache.
func (a *analysis[P]) updateCache() {
	mb, l := &a.coder.mb, &a.lists
	c := &mb.cache
	switch mb.kind {
	case typeI4x4:
		for i, mode := range a.modes4 {
			c.modes[cacheIndex[i]] = mode
		}
		a.decideChroma()
	case typeI8x8:
		for i, mode := range a.modes8 {
			setRectangle(&c.modes, i&1*2, i>>1*2, 2, 2, mode)
		}
		a.decideChroma()
	case typeI16x16:
		mb.mode16 = a.mode16
		a.decideChroma()
	case typeIPCM:
	case typePL0:
		switch mb.partition {
		case part16x16:
			a.store(0, &l[0].whole)
		case part16x8:
			a.store(0, &l[0].parts16x8[0])
			a.store(0, &l[0].parts16x8[1])
		case part8x16:
			a.store(0, &l[0].parts8x16[0])
			a.store(0, &l[0].parts8x16[1])
		}
	case typeP8x8:
		for i := range 4 {
			a.setReference(0, i&1*2, i>>1*2, 2, 2, l[0].parts8x8[i].index)
			a.storeSmall(i)
		}
	case typePSkip:
		mb.partition = part16x16
		a.setReference(0, 0, 0, 4, 4, 0)
		a.setVector(0, 0, 0, 4, 4, c.skipVector)
	case typeBSkip, typeBDirect:
		mb.partition = c.directPartition
		for i := range 4 {
			a.storeDirect8x8(i)
		}
	case typeB8x8:
		for i := range 4 {
			a.storePart8x8(i, true)
		}
	default:
		switch mb.partition {
		case part16x16:
			switch mb.kind {
			case typeBL0L0:
				a.storePair(searchPair[P]{&l[0].whole, &l[1].whole}, partL08x8, true)
			case typeBL1L1:
				a.storePair(searchPair[P]{&l[0].whole, &l[1].whole}, partL18x8, true)
			case typeBBiBi:
				a.storePair(searchPair[P]{&l[0].pair, &l[1].pair}, partBi8x8, true)
			}
		case part16x8:
			for i, part := range a.partitions16x8 {
				a.storePair(searchPair[P]{&l[0].parts16x8[i], &l[1].parts16x8[i]}, part, true)
			}
		case part8x16:
			for i, part := range a.partitions8x16 {
				a.storePair(searchPair[P]{&l[0].parts8x16[i], &l[1].parts8x16[i]}, part, true)
			}
		}
	}
}
