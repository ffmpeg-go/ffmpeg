// The decision about intra macroblocks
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

// These are the modes for the available neighbors. The index is the result of [neighborIndex]. The second index for the small
// blocks is 1 if the encoder must not use the samples at the top right.
var (
	modes16x16 = [5][]int{
		{predict16DC128},
		{predict16DCLeft, predict16H},
		{predict16DCTop, predict16V},
		{predict16V, predict16H, predict16DC},
		{predict16V, predict16H, predict16DC, predict16Plane},
	}
	modesChroma = [5][]int{
		{predictChromaDC128},
		{predictChromaDCLeft, predictChromaH},
		{predictChromaDCTop, predictChromaV},
		{predictChromaV, predictChromaH, predictChromaDC},
		{predictChromaV, predictChromaH, predictChromaDC, predictChromaPlane},
	}
	modesSmall = [5][]int8{
		{predictDC128},
		{predictDCLeft, predictH, predictHU},
		{predictDCTop, predictV, predictDDL, predictVL},
		{predictDC, predictH, predictV, predictDDL, predictVL, predictHU},
		{predictDC, predictH, predictV, predictDDL, predictDDR, predictVR, predictHD, predictVL, predictHU},
	}
	modes8x8 = [2][5][]int8{modesSmall, {
		{predictDC128},
		{predictDCLeft, predictH, predictHU},
		{},
		{predictH, predictHU},
		{predictH, predictHD, predictHU},
	}}
	modes4x4 = [2][5][]int8{modesSmall, {
		{predictDC128},
		{predictDCLeft, predictH, predictHU},
		{predictDCTop, predictV},
		{predictDC, predictH, predictV, predictHU},
		{predictDC, predictH, predictV, predictDDR, predictVR, predictHD, predictHU},
	}}

	// nearModes has the modes with a direction near the better one of the vertical and the horizontal modes. The indexes are: do
	// not use the samples at the top right, all neighbors are available, and the vertical mode is better.
	nearModes = [2][2][2][]int8{
		{
			{{predictHU}, {predictDDL, predictVL}},
			{{predictDDR, predictHD, predictHU}, {predictDDL, predictDDR, predictVR, predictVL}},
		},
		{
			{{predictHU}, {}},
			{{predictDDR, predictHD, predictHU}, {predictDDR, predictVR}},
		},
	}
)

// These are factors for the limits of the costs, for each quality of the search.
var (
	intra16Limits = [12]uint8{2, 2, 2, 3, 3, 4, 4, 4, 4, 4, 4, 4}
	intra8Limits  = [12]uint8{4, 4, 4, 5, 5, 5, 6, 6, 6, 6, 6, 6}
)

// neighborIndex returns the index in the tables of modes: 0 for no neighbors, 1 for the left one, 2 for the top one, 3 for the two,
// and 4 if the corner is also available.
//
// Parameters:
//   - neighbors: the available neighbors.
func neighborIndex(neighbors uint) int {
	const all = hasTop | hasLeft | hasTopLeft
	if neighbors&all == all {
		return 4
	}
	return int(neighbors & (hasTop | hasLeft))
}

// compareOutput compares a block of the output with the source.
//
// Parameters:
//   - compare: the comparisons for each size.
//   - size: the size of the block.
//   - plane: the plane.
//   - x, y: the position of the block in the macroblock.
func (h *coder[P]) compareOutput(compare *[blockSizes]compareFunc[P], size blockSize, plane, x, y int) int {
	return compare[size](
		h.mb.source(plane, x+y*sourceStride), sourceStride, h.mb.output(plane, x+y*outputStride), outputStride,
	)
}

// compareChroma compares a block of the two chroma planes with the source.
//
// Parameters:
//   - size: the size of the luma block.
//   - x, y: the position of the luma block.
func (h *coder[P]) compareChroma(size blockSize, x, y int) int {
	x, y, size = x>>h.chromaShiftX, y>>h.chromaShiftY, h.chromaSizes[size]
	return h.compareOutput(h.compare, size, 1, x, y) + h.compareOutput(h.compare, size, 2, x, y)
}

// predictIntra16 writes the prediction of a plane with 16x16 pixels.
//
// Parameters:
//   - plane: the plane.
//   - mode: the mode.
func (h *coder[P]) predictIntra16(plane, mode int) {
	if h.mb.lossless {
		h.predictLossless16(plane, mode)
	} else {
		h.predict16[mode](h.mb.around(plane, 0))
	}
}

// predictIntra4 writes the prediction of a luma block of 4x4 pixels.
//
// Parameters:
//   - index: the index of the block, from 0 to 15.
//   - mode: the mode.
func (h *coder[P]) predictIntra4(index int, mode int8) {
	if h.mb.lossless {
		h.predictLossless4(0, index, int(mode))
	} else {
		h.predict4[mode](h.mb.around(0, outputOffset[index]))
	}
}

// predictIntra8 writes the prediction of a luma block of 8x8 pixels.
//
// Parameters:
//   - index: the index of the block, from 0 to 3.
//   - mode: the mode.
//   - edges: the filtered neighbors.
func (h *coder[P]) predictIntra8(index int, mode int8, edges *edges8[P]) {
	if h.mb.lossless {
		h.predictLossless8(0, index, int(mode), edges)
	} else {
		predict8x8(h.mb.output(0, outputOffset[4*index]), edges, int(mode))
	}
}

// decideChroma finds the mode for the chroma of an intra macroblock.
func (a *analysis[P]) decideChroma() {
	h, mb := a.coder, &a.coder.mb
	if a.costChroma < mostCost {
		return
	}
	if h.chromaFormat() == chroma444 {
		a.costChroma = 0
		if mb.chromaMotion {
			// An approximation is sufficient here.
			h.predictIntra16(1, a.mode16)
			h.predictIntra16(2, a.mode16)
			a.costChroma = h.compareChroma(size16x16, 0, 0)
		}
		return
	}
	for _, mode := range modesChroma[neighborIndex(mb.neighborsIntra)] {
		mb.chromaMode = mode
		h.predictIntraChroma()
		cost := h.compareChroma(size16x16, 0, 0) + a.lambda*unsignedSize(int(codedChromaMode[mode]))
		a.chromaDirs[mode] = cost
		if cost < a.costChroma {
			a.costChroma, a.chromaMode = cost, mode
		}
	}
	mb.chromaMode = a.chromaMode
}

// decideIntra finds the modes for the luma of an intra macroblock.
//
// Parameters:
//   - costInter: the cost of the best inter type. The function stops early if intra types are not better.
func (a *analysis[P]) decideIntra(costInter int) {
	h := a.coder
	flags := pick(h.header.kind == sliceI, h.param.Analysis.Intra, h.param.Analysis.Inter)
	if h.param.AVCIntraClass == 0 && !a.decideIntra16(costInter) {
		return
	}
	if flags&PartitionI8x8 != 0 && !a.decideIntra8(costInter) {
		return
	}
	if flags&PartitionI4x4 != 0 {
		a.decideIntra4(costInter)
	}
}

// decideIntra16 finds the mode for the complete macroblock. It returns false if the encoder must not measure smaller blocks.
//
// Parameters:
//   - costInter: refer to [analysis.decideIntra].
func (a *analysis[P]) decideIntra16(costInter int) bool {
	h, mb := a.coder, &a.coder.mb
	limit := mostCost
	if a.fastIntra {
		limit = int(intra16Limits[mb.subpixel]) * costInter >> 1
	}
	for _, mode := range modes16x16[neighborIndex(mb.neighborsIntra)] {
		// The plane is slow, thus it must be probable.
		if mode == predict16Plane && !mb.lossless && a.cost16 > limit {
			break
		}
		h.predictIntra16(0, mode)
		cost := h.compareOutput(h.compare, size16x16, 0, 0, 0) + a.lambda*unsignedSize(int(codedMode16[mode]))
		a.cost16Dirs[mode] = cost
		if cost < a.cost16 {
			a.cost16, a.mode16 = cost, mode
		}
	}
	if h.header.kind == sliceB {
		a.cost16 += a.lambda * int(typeBitsB[typeI16x16])
	}
	return a.cost16 <= limit
}

// quickModes measures the vertical, the horizontal and the mean mode of a small block, and selects the other modes to measure.
//
// Parameters:
//   - available: the modes for the neighbors.
//   - expected: the mode that the decoder expects. It has no cost.
//   - measure: returns the cost of a mode.
func (a *analysis[P]) quickModes(available []int8, expected int8, measure func(mode int8) int) (costs [3]int, others []int8) {
	for mode := range int8(3) {
		costs[mode] = measure(mode)
	}
	vertical := costs[predictH] > costs[predictV]
	if expected < 3 {
		costs[expected] -= 3 * a.lambda
	}
	if a.exact < 1+toInt(a.fastIntra) {
		return costs, nearModes[toInt(a.avoidTopRight)][toInt(len(available) == 9)][toInt(vertical)]
	}
	return costs, available[3:]
}

// decideIntra8 finds the modes for the blocks of 8x8 pixels. It returns false if the encoder must not measure smaller blocks.
//
// Parameters:
//   - costInter: refer to [analysis.decideIntra].
func (a *analysis[P]) decideIntra8(costInter int) bool {
	h, mb := a.coder, &a.coder.mb
	compare := h.compare
	if !mb.lossless && mb.subpixel > 1 {
		compare = &h.k.sa8d
	}
	limit := pick(a.exact > 0, mostCost, min(costInter, a.cost16))
	cost := a.lambda * 4
	mb.lumaPattern = 0
	if h.header.kind == sliceB {
		cost += a.lambda * int(typeBitsB[typeI8x8])
	}
	var edges edges8[P]
	index := 0
	for ; ; index++ {
		x, y := index&1, index>>1
		best := mostCost
		expected := mb.cache.predictMode4(4 * index)
		modes := modes8x8[toInt(a.avoidTopRight && x == 1)][neighborIndex(mb.neighbors8[index])]
		filterEdges(mb.around(0, outputOffset[4*index]), &edges, mb.neighbors8[index], hasAll)
		measure := func(mode int8) int {
			h.predictIntra8(index, mode, &edges)
			return h.compareOutput(compare, size8x8, 0, 8*x, 8*y)
		}
		if !mb.lossless && len(modes) >= 6 {
			var costs [3]int
			costs, modes = a.quickModes(modes, expected, measure)
			for mode := int8(2); mode >= 0; mode-- {
				a.cost8Dirs[index][mode] = uint16(costs[mode] + 4*a.lambda)
				if costs[mode] < best {
					best, a.modes8[index] = costs[mode], mode
				}
			}
		}
		for _, mode := range modes {
			if best < 0 && a.exact < 2 {
				break
			}
			v := measure(mode)
			if expected == codedMode(mode) {
				v -= 3 * a.lambda
			}
			if v < best {
				best, a.modes8[index] = v, mode
			}
			a.cost8Dirs[index][mode] = uint16(v + 4*a.lambda)
		}
		cost += best + 3*a.lambda
		if index == 3 || cost > limit {
			break
		}
		// The next blocks need the decoded samples of this block.
		h.predictIntra8(index, a.modes8[index], &edges)
		setRectangle(&mb.cache.modes, 2*x, 2*y, 2, 2, a.modes8[index])
		h.encodeIntra8(0, index, a.modes8[index], &edges, false)
	}
	if index == 3 {
		a.cost8 = cost
		if mb.skipIntra != 0 {
			h.saveIntra(mb.pic.backup8[:], &mb.pic.backupNonzero8, &mb.pic.backupPattern8)
			if mb.skipIntra == 2 {
				copy(mb.pic.backupLarge[:], h.dct.large[:])
			}
		}
	} else {
		a.cost8 = mostCost
		cost = cost * [3]int{1024, 512, 341}[index] >> 8
	}
	return !a.earlyStop || min(cost, a.cost16) <= costInter*int(intra8Limits[mb.subpixel])>>2
}

// saveIntra keeps the results of the mode decision for [coder.restoreIntra].
//
// Parameters:
//   - samples: gets the decoded samples.
//   - counts: gets the flags of the blocks.
//   - pattern: gets the pattern of the luma.
func (h *coder[P]) saveIntra(samples []P, counts *[4][4]uint8, pattern *int) {
	h.k.copy(samples, 16, h.mb.output(0, 0), outputStride, 16, 16)
	for y := range counts {
		copy(counts[y][:], h.mb.cache.nonzero[cacheStart+8*y:])
	}
	*pattern = h.mb.lumaPattern
}

// decideIntra4 finds the modes for the blocks of 4x4 pixels.
//
// Parameters:
//   - costInter: refer to [analysis.decideIntra].
func (a *analysis[P]) decideIntra4(costInter int) {
	h, mb := a.coder, &a.coder.mb
	cost := a.lambda * (24 + 16)
	limit := mostCost
	if a.earlyStop {
		limit = min(costInter, a.cost16, a.cost8)
		if a.exact > 0 {
			limit = limit * (10 - toInt(a.fastIntra)) / 8
		}
	}
	mb.lumaPattern = 0
	if h.header.kind == sliceB {
		cost += a.lambda * int(typeBitsB[typeI4x4])
	}
	index := 0
	for ; ; index++ {
		best := mostCost
		expected := mb.cache.predictMode4(index)
		modes := modes4x4[toInt(a.avoidTopRight && index&5 == 5)][neighborIndex(mb.neighbors4[index])]
		h.extendTopRight(0, index)
		measure := func(mode int8) int {
			h.predictIntra4(index, mode)
			return h.compareOutput(h.compare, size4x4, 0, 4*blockX[index], 4*blockY[index])
		}
		if !mb.lossless && len(modes) >= 6 {
			var costs [3]int
			costs, modes = a.quickModes(modes, expected, measure)
			best, a.modes4[index] = costs[predictDC], predictDC
			for _, mode := range [2]int8{predictH, predictV} {
				if costs[mode] < best {
					best, a.modes4[index] = costs[mode], mode
				}
			}
		}
		if best > 0 {
			for _, mode := range modes {
				v := measure(mode)
				if expected == codedMode(mode) {
					v -= 3 * a.lambda
					if v <= 0 {
						best, a.modes4[index] = v, mode
						break
					}
				}
				if v < best {
					best, a.modes4[index] = v, mode
				}
			}
		}
		cost += best + 3*a.lambda
		if cost > limit || index == 15 {
			break
		}
		h.predictIntra4(index, a.modes4[index])
		mb.cache.modes[cacheIndex[index]] = a.modes4[index]
		h.encodeIntra4(0, index, a.modes4[index], false)
	}
	a.cost4 = mostCost
	if index == 15 {
		a.cost4 = cost
		if mb.skipIntra != 0 {
			h.saveIntra(mb.pic.backup4[:], &mb.pic.backupNonzero4, &mb.pic.backupPattern4)
			if mb.skipIntra == 2 {
				copy(mb.pic.backupSmall[:], h.dct.small[:])
			}
		}
	}
}

// measureIntra calculates the real costs of the intra types.
//
// Parameters:
//   - limit: the largest cost from the comparisons.
func (a *analysis[P]) measureIntra(limit int) {
	if !a.earlyStop {
		limit = mostCost
	}
	measure := func(kind macroblockType, cost *int) {
		if *cost >= limit {
			*cost = mostCost
			return
		}
		a.coder.mb.kind = kind
		a.updateCache()
		*cost = a.macroblockCost(a.lambda2)
	}
	measure(typeI16x16, &a.cost16)
	measure(typeI4x4, &a.cost4)
	measure(typeI8x8, &a.cost8)
	if a.cost8 < mostCost {
		a.pattern8 = a.coder.mb.lumaPattern
	}
}

// refineIntra calculates the real costs of the modes for the selected intra type.
func (a *analysis[P]) refineIntra() {
	h, mb := a.coder, &a.coder.mb
	mb.skipIntra = 0
	if mb.kind == typeI16x16 {
		old, best := a.mode16, a.cost16
		limit := mostCost
		if a.earlyStop {
			limit = a.cost16Dirs[old] * 9 / 8
		}
		for _, mode := range modes16x16[neighborIndex(mb.neighborsIntra)] {
			if mode == old || a.cost16Dirs[mode] > limit {
				continue
			}
			mb.mode16 = mode
			if cost := h.macroblockCost(a.lambda2); cost < best {
				best, a.mode16 = cost, mode
			}
		}
	}
	if h.hasSmallChroma() {
		a.refineChroma()
	}
	switch mb.kind {
	case typeI4x4:
		a.refineIntra4()
	case typeI8x8:
		a.refineIntra8()
	}
}

// refineChroma calculates the real costs of the modes for the chroma.
func (a *analysis[P]) refineChroma() {
	h, mb := a.coder, &a.coder.mb
	modes := modesChroma[neighborIndex(mb.neighborsIntra)]
	if len(modes) < 2 {
		return
	}
	limit := mostCost
	if a.earlyStop {
		limit = a.costChroma * 5 / 4
	}
	var buffer [4]int
	list := buffer[:0]
	for _, mode := range modes {
		if a.chromaDirs[mode] < limit && mode != a.chromaMode {
			list = append(list, mode)
		}
	}
	if len(list) == 0 {
		return
	}
	pattern, lambda := mb.chromaPattern, int(lambda2Table[mb.chromaQuantizer])
	// The macroblock still has the data for the current mode.
	best := h.chromaCost(lambda, a.chromaMode, false)
	for _, mode := range list {
		mb.chromaMode = mode
		h.predictIntraChroma()
		// If a mode has no levels, the encoder does not transform the other modes, because they are probably not better.
		if cost := h.chromaCost(lambda, mode, mb.chromaPattern != 0); cost < best {
			best, a.chromaMode, pattern = cost, mode, mb.chromaPattern
		}
	}
	mb.chromaMode, mb.chromaPattern = a.chromaMode, pattern
}

// refineIntra4 calculates the real costs of the modes for the blocks of 4x4 pixels.
func (a *analysis[P]) refineIntra4() {
	h, mb := a.coder, &a.coder.mb
	planes := h.lumaPlanes()
	for index := range 16 {
		var samples [3][16]P
		var counts [3]uint8
		for plane := range planes {
			h.extendTopRight(plane, index)
		}
		best := uint64(mostDistortion)
		for _, mode := range modes4x4[toInt(a.avoidTopRight && index&5 == 5)][neighborIndex(mb.neighbors4[index])] {
			cost := h.intra4Cost(a.lambda2, index, mode)
			if cost >= best {
				continue
			}
			best, a.modes4[index] = cost, mode
			for plane := range planes {
				h.k.copy(samples[plane][:], 4, mb.output(plane, outputOffset[index]), outputStride, 4, 4)
				counts[plane] = mb.cache.nonzero[cacheIndex[index+16*plane]]
			}
		}
		for plane := range planes {
			h.k.copy(mb.output(plane, outputOffset[index]), outputStride, samples[plane][:], 4, 4, 4)
			mb.cache.nonzero[cacheIndex[index+16*plane]] = counts[plane]
		}
		mb.cache.modes[cacheIndex[index]] = a.modes4[index]
	}
}

// refineIntra8 calculates the real costs of the modes for the blocks of 8x8 pixels.
func (a *analysis[P]) refineIntra8() {
	h, mb := a.coder, &a.coder.mb
	planes := h.lumaPlanes()
	var edges [3]edges8[P]
	for index := range 4 {
		// The function keeps only the samples and the flags that the next blocks need.
		var samples [3][64]P
		var counts [3][2][2]uint8
		at := int(cacheIndex[4*index])
		pattern, limit := 0, mostCost
		if a.earlyStop {
			limit = int(a.cost8Dirs[index][a.modes8[index]]) * 11 / 8
		}
		for plane := range planes {
			filterEdges(mb.around(plane, outputOffset[4*index]), &edges[plane], mb.neighbors8[index], hasAll)
		}
		best := uint64(mostDistortion)
		for _, mode := range modes8x8[toInt(a.avoidTopRight && index&1 == 1)][neighborIndex(mb.neighbors8[index])] {
			if int(a.cost8Dirs[index][mode]) > limit {
				continue
			}
			mb.lumaPattern = a.pattern8
			cost := h.intra8Cost(a.lambda2, index, mode, &edges)
			if cost >= best {
				continue
			}
			best, a.modes8[index], pattern = cost, mode, mb.lumaPattern
			for plane := range planes {
				h.k.copy(samples[plane][:], 8, mb.output(plane, outputOffset[4*index]), outputStride, 8, 8)
				// The reference encoder uses this position also for the chroma planes, thus it does not keep all their flags.
				for row := range 2 {
					copy(counts[plane][row][:], mb.cache.nonzero[at+8*row+16*plane:])
				}
			}
		}
		a.pattern8 = pattern
		for plane := range planes {
			h.k.copy(mb.output(plane, outputOffset[4*index]), outputStride, samples[plane][:], 8, 8, 8)
			for row := range 2 {
				copy(mb.cache.nonzero[at+8*row+16*plane:], counts[plane][row][:])
			}
		}
		setRectangle(&mb.cache.modes, index&1*2, index>>1*2, 2, 2, a.modes8[index])
	}
}
