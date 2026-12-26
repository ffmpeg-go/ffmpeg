// The storage of the macroblocks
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

// Ported to Go from common/macroblock.c in x264 core 165, commit b35605ac.

package x264

// findMacroblockStrengths calculates the strengths of the edges of the current macroblock for the deblocking filter.
func (h *coder[P]) findMacroblockStrengths() {
	mb := &h.mb
	s := mb.cache.strengths
	if mb.kind.intra() {
		s.set(0, 1, 3, 3)
		s.set(1, 1, 3, 3)
		return
	}
	if mb.largeTransform && h.sps.chroma != chroma444 {
		// If all blocks at the edges have coefficients, all edges have the same strength.
		if mask := 0xf >> h.chromaShiftY; mb.lumaPattern&mask == mask {
			for _, edge := range [3]int{0, 2, 4} {
				s.set(0, edge, 1, 2)
			}
			s.set(1, 0, 5, 2)
			return
		}
	}
	var changed uint
	if h.header.disableDeblocking != 2 {
		changed = mb.neighborsFrame &^ mb.neighbors
		mb.neighbors = mb.neighborsFrame
	}
	if h.header.mbaff && mb.neighbors&hasLeft != 0 && mb.fields[mb.at-1] != mb.interlaced {
		// The filter uses different left neighbors than the prediction.
		mb.left = [2]int{mb.at - 1, mb.at - 1}
		if mb.y&1 != 0 {
			mb.left[0] -= mb.stride
		} else {
			mb.left[1] += mb.stride
		}
	}
	if changed != 0 {
		h.loadOtherSlices(changed)
	}
	if h.param.Analysis.WeightedP == weightSmart && h.header.kind == sliceP {
		references := &mb.cache.reference[0]
		for y := -1; y < 4; y++ {
			for x := -1; x < 4; x++ {
				if x >= 0 || y >= 0 {
					at := cacheStart + x + 8*y
					references[at] = mb.deblockReferences[references[at]+2]
				}
			}
		}
	}
	if !h.param.CABAC && h.pps.transform8x8 {
		h.mergeCounts()
	}
	h.k.findStrengths(&mb.cache, s, int16(4>>toInt(mb.interlaced)), 1+toInt(h.header.kind == sliceB))
	if h.header.mbaff {
		h.findMixedStrengths(s)
	}
}

// loadOtherSlices loads the data of neighbors that are in a different slice.
//
// Parameters:
//   - changed: the neighbors to load.
func (h *coder[P]) loadOtherSlices(changed uint) {
	mb := &h.mb
	c := &mb.cache
	t := &leftTables[3]
	if h.header.mbaff {
		t = mb.leftTable
	}
	if changed&hasTop != 0 {
		copy(c.nonzero[cacheStart-8:][:4], mb.nonzero[mb.top][12:])
	}
	if changed&hasLeft != 0 {
		for i := range 4 {
			c.nonzero[cacheStart-1+8*i] = mb.nonzero[mb.left[i>>1]][t.nonzero[i]]
		}
	}
	for list := range 1 + toInt(h.header.kind == sliceB) {
		references, vectors := &c.reference[list], &c.vectors[list]
		if changed&hasTop != 0 {
			top8 := (2*mb.topRow+1)*mb.stride8 + 2*mb.x
			for i := range 4 {
				references[cacheStart-8+i] = mb.references[list][top8+i>>1]
			}
			copy(vectors[cacheStart-8:][:4], mb.vectors[list][(4*mb.topRow+3)*mb.stride4+4*mb.x:])
		}
		if changed&hasLeft != 0 {
			for i := range 4 {
				half := i >> 1
				references[cacheStart-1+8*i] = mb.references[list][mb.left8[half]+1+mb.stride8*t.references[2*half]]
				vectors[cacheStart-1+8*i] = mb.vectors[list][mb.left4[half]+3+mb.stride4*t.vectors[i]]
			}
		}
	}
}

// mergeCounts makes the counts of the coefficients equal in blocks with the 8x8 transform. The variable length code divides the
// coefficients of a large block between four small blocks, but the filter needs the state of the complete block.
func (h *coder[P]) mergeCounts() {
	mb := &h.mb
	counts := &mb.cache.nonzero
	// any returns 1 if a large block of a neighbor has coefficients.
	any := func(neighbor, first int) uint8 {
		n := &mb.nonzero[neighbor]
		return uint8(toInt(n[first]|n[first+1]|n[first+4]|n[first+5] != 0))
	}
	if mb.neighbors&hasTop != 0 && mb.largeTransforms[mb.top] {
		for i := range 4 {
			counts[cacheStart-8+i] = any(mb.top, 8+i&2)
		}
	}
	if mb.neighbors&hasLeft != 0 {
		for i := range 4 {
			if neighbor := mb.left[i>>1]; mb.largeTransforms[neighbor] {
				counts[cacheStart-1+8*i] = any(neighbor, 2+8*(i>>1))
			}
		}
	}
	if mb.largeTransform {
		for i := range 4 {
			at := cacheIndex[4*i]
			v := uint8(toInt(counts[at]|counts[at+1]|counts[at+8]|counts[at+9] != 0))
			counts[at], counts[at+1], counts[at+8], counts[at+9] = v, v, v, v
		}
	}
}

// mixedRows has the rows of the left macroblocks at an edge between fields and frames. The indexes are the type of the current
// macroblock, its position in the pair, and the eighth of the edge.
var mixedRows = [2][2][8]uint8{
	{{0, 0, 0, 0, 1, 1, 1, 1}, {2, 2, 2, 2, 3, 3, 3, 3}},
	{{0, 1, 2, 3, 0, 1, 2, 3}, {0, 1, 2, 3, 0, 1, 2, 3}},
}

// findMixedStrengths calculates the strengths of the edges between macroblocks with fields and with frames.
//
// Parameters:
//   - s: gets the strengths.
func (h *coder[P]) findMixedStrengths(s *strengths) {
	mb := &h.mb
	split := !h.param.CABAC && h.pps.transform8x8 // The counts of a large block are in four small blocks.
	strength := func(a, b uint8) uint8 { return 1 + uint8(toInt(a|b != 0)) }
	if mb.neighbors&hasLeft != 0 && mb.fields[mb.left[0]] != mb.interlaced {
		for i, row := range mixedRows[toInt(mb.interlaced)][mb.y&1] {
			neighbor := mb.left[pick(mb.interlaced, i>>2, i&1)]
			counts := &mb.nonzero[neighbor]
			left := counts[3+4*row]
			if split && mb.largeTransforms[neighbor] {
				first := 2 + 4*(row&^1)
				left = counts[first] | counts[first+1] | counts[first+4] | counts[first+5]
			}
			v := strength(left, mb.cache.nonzero[cacheStart+8*(i>>1)])
			if mb.interlaced {
				s[0][i&^3][i&3] = v
			} else {
				s[0][4*(i&1)][i>>1] = v
			}
		}
	}
	if mb.neighbors&hasTop == 0 || mb.fields[mb.top] == mb.interlaced {
		return
	}
	if mb.y&1 != 0 || mb.interlaced {
		for i := range 4 {
			s[1][0][i] = max(s[1][0][i], 1)
		}
		return
	}
	// The filter processes the first rows of the macroblock one time for each field.
	for field := range 2 {
		neighbor := mb.at - (2-field)*mb.stride
		counts := &mb.nonzero[neighbor]
		for i := range 4 {
			top := counts[12+i]
			if split && mb.largeTransforms[neighbor] {
				first := 8 + i&2
				top = counts[first] | counts[first+1] | counts[first+4] | counts[first+5]
			}
			s[1][4*field][i] = strength(top, mb.cache.nonzero[cacheStart+i])
		}
	}
}

// storePictures writes the decoded macroblock to the picture. It also keeps the last rows for the prediction of the macroblocks
// below.
func (h *coder[P]) storePictures() {
	mb := &h.mb
	mbaff := h.header.mbaff
	// In a picture with pairs, the first two borders have the last two rows of the pair, or the last row of each field.
	target := mb.y & 1
	if mbaff && mb.y&1 == 0 {
		target = pick(mb.interlaced, 0, 2)
	}
	step := h.output.stride << toInt(mbaff && mb.interlaced)
	for p := range h.output.planeCount {
		pairs, shift := h.planeShape(p)
		rows := 16 >> shift
		// save copies a row to a border.
		save := func(target, row int) {
			border := h.borders[target][p][borderStart+16*mb.x:]
			if pairs {
				copy(border[:8], mb.output(1, row*outputStride))
				copy(border[8:16], mb.output(2, row*outputStride))
			} else {
				copy(border[:16], mb.output(p, row*outputStride))
			}
		}
		save(target, rows-1)
		if mbaff && mb.y&1 != 0 {
			save(pick(mb.interlaced, 2, 0), pick(mb.interlaced, rows/2-1, rows-2))
		}
		dst := h.output.planes[p][h.output.at[p]+mb.pixelOffset(h.output.stride, rows, mbaff):]
		if pairs {
			interleave(dst, step, mb.output(1, 0), outputStride, mb.output(2, 0), outputStride, 8, rows)
		} else {
			h.k.copy(dst, step, mb.output(p, 0), outputStride, 16, 16)
		}
	}
}

// saveMacroblock copies the data of the current macroblock from the cache to the tables.
func (h *coder[P]) saveMacroblock() {
	mb := &h.mb
	c := &mb.cache
	at := mb.at
	kind := mb.kind
	if kind == typeI8x8 {
		kind = typeI4x4
	}
	intra := kind.intra()
	h.storePictures()
	mb.types[at], mb.slices[at] = kind, int32(h.header.first)
	mb.partitions[at] = pick(intra, part16x16, mb.partition)
	mb.previous = at

	modes := &mb.modes[at]
	switch {
	case kind == typeI4x4:
		copy(modes[:4], c.modes[cacheIndex[10]:])
		modes[4], modes[5], modes[6], modes[7] = c.modes[cacheIndex[5]], c.modes[cacheIndex[7]], c.modes[cacheIndex[13]], 0
	case !h.param.ConstrainedIntra || intra:
		*modes = [8]int8{predictDC, predictDC, predictDC, predictDC, predictDC, predictDC, predictDC, predictDC}
	default:
		*modes = [8]int8{-1, -1, -1, -1, -1, -1, -1, -1}
	}

	if kind == typeIPCM {
		mb.quantizers[at], mb.lastDifference = 0, 0
		mb.chromaPattern, mb.lumaPattern = pick(h.sps.chroma == chroma444, 0, 2), 0xf
		mb.patterns[at] = int16(mb.chromaPattern<<4 | mb.lumaPattern | 0x1700)
		mb.largeTransform = false
		for _, i := range cacheIndex[:48] {
			c.nonzero[i] = uint8(pick(h.param.CABAC, 1, 16))
		}
	} else {
		if mb.kind != typeI16x16 && mb.lumaPattern == 0 && mb.chromaPattern == 0 {
			mb.quantizer = mb.lastQuantizer
		}
		mb.quantizers[at] = int8(mb.quantizer)
		mb.lastDifference = mb.quantizer - mb.lastQuantizer
		mb.lastQuantizer = mb.quantizer
	}

	counts := &mb.nonzero[at]
	for p := range 3 {
		for row := range pick(p > 0 && h.sps.chroma < chroma422, 2, 4) {
			copy(counts[16*p+4*row:][:4], c.nonzero[p*cacheLuma+cacheStart+8*row:])
		}
	}
	if mb.lumaPattern == 0 && mb.kind != typeI8x8 {
		mb.largeTransform = false
	}
	mb.largeTransforms[at] = mb.largeTransform
	if h.header.kind != sliceI {
		for list := range 1 + toInt(h.header.kind == sliceB) {
			h.saveVectors(list, intra)
		}
	}
	if h.param.CABAC {
		h.saveCABAC(kind)
	}
}

// saveVectors saves the vectors and the reference pictures.
//
// Parameters:
//   - list: the list.
//   - intra: the macroblock is an intra macroblock.
func (h *coder[P]) saveVectors(list int, intra bool) {
	mb := &h.mb
	references, vectors := mb.references[list][mb.at8:], mb.vectors[list][mb.at4:]
	for y := range 2 {
		for x := range 2 {
			references[y*mb.stride8+x] = pick(intra, -1, mb.cache.reference[list][cacheStart+2*x+16*y])
		}
	}
	for y := range 4 {
		row := vectors[y*mb.stride4:][:4]
		if intra {
			clear(row)
		} else {
			copy(row, mb.cache.vectors[list][cacheStart+8*y:])
		}
	}
}

// saveCABAC saves the data that selects the contexts of the arithmetic coder.
//
// Parameters:
//   - kind: the type of the macroblock.
func (h *coder[P]) saveCABAC(kind macroblockType) {
	mb := &h.mb
	mb.chromaModes[mb.at] = predictChromaDC
	if kind.intra() && kind != typeIPCM {
		mb.chromaModes[mb.at] = int8(codedChromaMode[mb.chromaMode])
	}
	for list := range 1 + toInt(h.header.kind == sliceB) {
		if mb.differences[list] == nil {
			continue
		}
		differences, cached := &mb.differences[list][mb.at], &mb.cache.differences[list]
		if kind.intra() || kind.skip() || kind == typeBDirect {
			*differences = [8][2]uint8{}
			continue
		}
		copy(differences[:4], cached[cacheIndex[10]:])
		differences[4], differences[5], differences[6] = cached[cacheIndex[5]], cached[cacheIndex[7]], cached[cacheIndex[13]]
	}
	if h.header.kind != sliceB {
		return
	}
	var skips uint8
	switch kind {
	case typeBSkip, typeBDirect:
		skips = 0xf
	case typeB8x8:
		for i, part := range mb.subPartitions {
			skips |= uint8(toInt(part == partDirect8x8) << i)
		}
	}
	mb.skips[mb.at] = skips
}

// initBipredict calculates the weights for the predictions from two pictures. They depend on the times of the pictures.
func (h *coder[P]) initBipredict() {
	mb := &h.mb
	fields := 1 + toInt(h.header.mbaff)
	for shift := range fields {
		for field := range fields {
			// poc returns the time of a reference picture or of one of its fields.
			poc := func(list, i int) int {
				f := h.references[list][i>>shift]
				return f.poc + shift*f.deltaPOC[field^i&1]
			}
			current := h.output.poc + shift*h.output.deltaPOC[field]
			for i := range h.referenceCounts[0] << shift {
				for j := range h.referenceCounts[1] << shift {
					distance, w := 256, 32
					if td := clip(poc(1, j)-poc(0, i), -128, 127); td != 0 {
						tb := clip(current-poc(0, i), -128, 127)
						tx := (16384 + abs(td)>>1) / td
						distance = clip((tb*tx+32)>>6, -1024, 1023)
						if s := distance >> 2; h.param.Analysis.WeightedB && s >= -64 && s <= 128 {
							w = 64 - s
						}
					}
					mb.distanceBuffers[shift][field][i][j] = int16(distance)
					mb.weightBuffersB[shift][field][i][j] = int8(w)
				}
			}
		}
	}
}
