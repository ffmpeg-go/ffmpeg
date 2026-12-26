// Macroblocks with the arithmetic code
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

// Ported to Go from encoder/cabac.c and encoder/rdo.c in x264 core 165, commit b35605ac.

package x264

import "math/bits"

// residualContexts has the contexts for the coefficients of a category.
type residualContexts struct {
	significant, last [64]uint16
	level             int
	greater           *[8]uint8 // The offsets for the levels greater than one.
}

// tallChromaCategory is an additional category for the mean values of the chroma in the format 4:2:2.
const tallChromaCategory = categories

// contextsFor has the contexts for each category. The first index is 1 for fields.
var contextsFor = func() (all [2][categories + 1]residualContexts) {
	for field := range all {
		for category := range all[field] {
			c, base := &all[field][category], category
			c.greater = &levelContexts
			if category == tallChromaCategory {
				base, c.greater = catChromaDC, &chromaLevelContexts
			}
			c.level = int(levelStarts[base])
			for i := range c.last[:63] {
				significant, last := i, i
				switch category {
				case catLuma8x8, catBlue8x8, catRed8x8:
					significant, last = int(significantOffsets8[field][i]), int(lastOffsets8[i])
				case tallChromaCategory:
					significant = int(tallChromaOffsets[min(i, len(tallChromaOffsets)-1)])
					last = significant
				}
				c.significant[i] = significantStarts[field][base] + uint16(significant)
				c.last[i] = lastStarts[field][base] + uint16(last)
			}
		}
	}
	return all
}()

// The coder of the levels has eight nodes. Nodes 0 to 3 count the levels of one, and nodes 4 to 7 count the greater levels.
// The standard has one node less for the mean values of the chroma in the format 4:2:2. That changes nothing in the format
// 4:2:0.
var (
	firstLevelContexts  = [8]uint8{1, 2, 3, 4}
	levelContexts       = [8]uint8{5, 5, 5, 5, 6, 7, 8, 9}
	chromaLevelContexts = [8]uint8{5, 5, 5, 5, 6, 7, 8, 8}
	nodesAfterOne       = [8]uint8{1, 2, 3, 3, 4, 5, 6, 7}
	nodesAfterGreater   = [8]uint8{4, 4, 4, 4, 5, 6, 7, 7}
)

// codedBlockStarts has the first context for the flag that a block has coefficients, for each category.
var codedBlockStarts = [categories]int{85, 89, 93, 97, 101, 1012, 460, 464, 468, 1016, 472, 476, 480, 1020}

// vectorContexts has the context for each unary symbol of a vector.
var vectorContexts = [8]int{3, 4, 5, 6, 6, 6, 6, 6}

// typeSymbolsB has the symbols for the types of the macroblocks in B slices, from the lowest bit. The highest bit shows the end.
// The indexes are the type and the partition.
var typeSymbolsB = [9][3]uint8{
	{0x31, 0x29, 0x4}, {0x35, 0x2D}, {0x43, 0x63}, {0x3D, 0x2F}, {0x39, 0x25, 0x6}, {0x53, 0x73}, {0x4B, 0x6B}, {0x5B, 0x7B},
	{0x47, 0x67, 0x21},
}

// cabacCoder codes macroblocks with the arithmetic code.
type cabacCoder[P sample] struct {
	arithmeticCoder
	h *coder[P]
}

// startCount implements [entropyCoder].
func (c *cabacCoder[P]) startCount() {
	c.size = 0
	c.copyStates(&c.h.cabac.states)
}

// copyStates copies the states of all contexts that the format of the chroma uses.
//
// Parameters:
//   - states: the states.
func (c *cabacCoder[P]) copyStates(states *contextStates) {
	if c.h.chromaFormat() == chroma444 {
		c.states = *states
	} else {
		*(*[contextCount]uint8)(c.states[:]) = [contextCount]uint8(states[:])
	}
}

// counted implements [entropyCoder].
func (c *cabacCoder[P]) counted() int { return c.size }

// intraType codes the type of an intra macroblock.
//
// Parameters:
//   - contexts: the contexts of the symbols.
func (c *cabacCoder[P]) intraType(contexts [6]int) {
	mb := &c.h.mb
	switch mb.kind {
	case typeI4x4, typeI8x8:
		c.decideOnce(contexts[0], 0)
	case typeIPCM:
		c.decideOnce(contexts[0], 1)
		c.flush(c.h.frameIndex)
	default:
		mode := int(codedMode16[mb.mode16])
		c.decideOnce(contexts[0], 1)
		c.terminal()
		c.decideOnce(contexts[1], toInt(mb.lumaPattern != 0))
		if mb.chromaPattern == 0 {
			c.decideOnce(contexts[2], 0)
		} else {
			c.decide(contexts[2], 1)
			c.decideOnce(contexts[3], mb.chromaPattern>>1)
		}
		c.decide(contexts[4], mode>>1)
		c.decideOnce(contexts[5], mode&1)
	}
}

// fieldFlag writes the flag that shows if a pair has field macroblocks.
func (c *cabacCoder[P]) fieldFlag() {
	mb := &c.h.mb
	context := 70
	if mb.fieldFlag && mb.x > 0 {
		context++
	}
	if mb.topPair >= 0 && int(mb.slices[mb.topPair]) == c.h.header.first && mb.fields[mb.topPair] {
		context++
	}
	c.decideOnce(context, toInt(mb.interlaced))
	mb.fieldFlag = mb.interlaced
}

// blockMode implements [entropyCoder].
func (c *cabacCoder[P]) blockMode(index int, mode int8) {
	expected := c.h.mb.cache.predictMode4(index)
	mode = codedMode(mode)
	if mode == expected {
		c.decide(68, 1)
		return
	}
	c.decide(68, 0)
	if mode > expected {
		mode--
	}
	v := int(mode)
	c.decide(69, v&1)
	c.decide(69, v>>1&1)
	c.decide(69, v>>2)
}

// chromaMode codes the mode of the chroma in an intra macroblock.
func (c *cabacCoder[P]) chromaMode() {
	mb := &c.h.mb
	mode := int(codedChromaMode[mb.chromaMode])
	context := 64
	if mb.neighbors&hasLeft != 0 && mb.chromaModes[mb.left[0]] != 0 {
		context++
	}
	if mb.neighbors&hasTop != 0 && mb.chromaModes[mb.top] != 0 {
		context++
	}
	c.decideOnce(context, toInt(mode > 0))
	if mode > 0 {
		c.decide(67, toInt(mode > 1))
		if mode > 1 {
			c.decideOnce(67, toInt(mode > 2))
		}
	}
}

// intraPattern implements [entropyCoder].
func (c *cabacCoder[P]) intraPattern() { c.lumaPattern() }

// lumaPattern codes the bits that tell which blocks of 8x8 pixels have coefficients.
func (c *cabacCoder[P]) lumaPattern() {
	mb := &c.h.mb
	pattern, left, top := mb.lumaPattern, mb.cache.patternLeft, mb.cache.patternTop
	c.decide(76-left>>1&1-top>>1&2, pattern&1)
	c.decide(76-pattern&1-top>>2&2, pattern>>1&1)
	c.decide(76-left>>3&1-pattern<<1&2, pattern>>2&1)
	c.decideOnce(76-pattern>>2&1-pattern&2, pattern>>3&1)
}

// chromaPattern codes which coefficients the chroma has.
func (c *cabacCoder[P]) chromaPattern() {
	mb := &c.h.mb
	left, top := 0, 0
	if mb.cache.patternLeft != -1 {
		left = mb.cache.patternLeft & 0x30
	}
	if mb.cache.patternTop != -1 {
		top = mb.cache.patternTop & 0x30
	}
	context := 77 + toInt(left != 0) + 2*toInt(top != 0)
	if mb.chromaPattern == 0 {
		c.decideOnce(context, 0)
		return
	}
	c.decideOnce(context, 1)
	c.decideOnce(81+toInt(left == 0x20)+2*toInt(top == 0x20), mb.chromaPattern>>1)
}

// chromaPrediction implements [entropyCoder].
func (c *cabacCoder[P]) chromaPrediction() {
	c.chromaMode()
	c.chromaPattern()
}

// quantizerChange codes the change of the quantizer.
func (c *cabacCoder[P]) quantizerChange() {
	mb := &c.h.mb
	difference := c.h.quantizerDifference(mb.patterns[mb.at] == 0, c.counting)
	context := 0
	if mb.lastDifference != 0 && (mb.types[mb.previous] == typeI16x16 || mb.patterns[mb.previous]&0x3F != 0) {
		context = 1
	}
	if difference != 0 {
		count := 2*difference - 1
		if difference < 0 {
			count = -2 * difference
		}
		// The decoder calculates the quantizer modulo the number of quantizers.
		if most := maxQuantizerSpec[P](); count >= most && count != most+1 {
			count = 2*most + 1 - count
		}
		for ; count > 0; count-- {
			c.decide(60+context, 1)
			context = 2 + context>>1
		}
	}
	c.decideOnce(60+context, 0)
}

// skipFlag writes the flag that shows if the macroblock is skipped.
//
// Parameters:
//   - skipped: the value.
func (c *cabacCoder[P]) skipFlag(skipped bool) {
	context := c.h.mb.cache.neighborSkips + 11
	if c.h.header.kind != sliceP {
		context += 13
	}
	c.decide(context, toInt(skipped))
}

// subPartitionP implements [entropyCoder].
func (c *cabacCoder[P]) subPartitionP(part partition) {
	if part == partL08x8 {
		c.decide(21, 1)
		return
	}
	c.decide(21, 0)
	if part == partL08x4 {
		c.decide(22, 0)
		return
	}
	c.decide(22, 1)
	c.decide(23, toInt(part == partL04x8))
}

// subPartitionB codes the partition of a block of 8x8 pixels in a B slice.
//
// Parameters:
//   - part: the partition.
func (c *cabacCoder[P]) subPartitionB(part partition) {
	if part == partDirect8x8 {
		c.decide(36, 0)
		return
	}
	c.decide(36, 1)
	if part == partBi8x8 {
		c.decide(37, 1)
		c.decide(38, 0)
		c.decide(39, 0)
		c.decide(39, 0)
		return
	}
	c.decide(37, 0)
	c.decide(39, toInt(part == partL18x8))
}

// transformSize codes which transform the luma uses.
func (c *cabacCoder[P]) transformSize() {
	c.decideOnce(399+c.h.mb.cache.neighborTransforms, toInt(c.h.mb.largeTransform))
}

// reference codes the reference of a block. The function does nothing if the list has only one picture.
//
// Parameters:
//   - list: the list.
//   - index: the block.
func (c *cabacCoder[P]) reference(list, index int) {
	if c.h.mb.pic.referenceCounts[list] <= 1 {
		return
	}
	cache := &c.h.mb.cache
	at := int(cacheIndex[index])
	isB := c.h.header.kind == sliceB
	context := 54
	if cache.reference[list][at-1] > 0 && !(isB && cache.skip[at-1]) {
		context++
	}
	if cache.reference[list][at-8] > 0 && !(isB && cache.skip[at-8]) {
		context += 2
	}
	for range max(cache.reference[list][at], 0) {
		c.decide(context, 1)
		context = 58 + (context-54)>>2
	}
	c.decide(context, 0)
}

// component codes one component of the difference of a vector. The function returns the value for the contexts of the next
// blocks.
//
// Parameters:
//   - base: the first context.
//   - near: the sum of the values of the two neighbors.
//   - difference: the component.
func (c *cabacCoder[P]) component(base, near, difference int) uint8 {
	first := base + toInt(near > 2) + toInt(near > 32)
	if difference == 0 {
		c.decide(first, 0)
		return 0
	}
	size := abs(difference)
	c.decide(first, 1)
	if size < 4 {
		for i := range size - 1 {
			c.decide(base+vectorContexts[i], 1)
		}
		c.decide(base+vectorContexts[size-1], 0)
	} else {
		for i := range 3 {
			c.decide(base+vectorContexts[i], 1)
		}
		c.ones(base+6, min(size, 9)-4, size < 9)
		if size >= 9 {
			c.exponential(3, size-9)
		}
	}
	c.bypass(toInt(difference < 0))
	return uint8(min(size, 66)) // A larger value has no effect on the contexts.
}

// vector implements [entropyCoder].
func (c *cabacCoder[P]) vector(list, index, width, height int) {
	cache := &c.h.mb.cache
	at := int(cacheIndex[index])
	expected, actual := c.h.predictVector(list, index, width), cache.vectors[list][at]
	left, top := cache.differences[list][at-1], cache.differences[list][at-8]
	value := [2]uint8{
		c.component(40, int(left[0])+int(top[0]), int(actual[0])-int(expected[0])),
		c.component(47, int(left[1])+int(top[1]), int(actual[1])-int(expected[1])),
	}
	setRectangle(&cache.differences[list], blockX[index], blockY[index], width, height, value)
}

// intraHeader codes the type and the modes of an intra macroblock.
func (c *cabacCoder[P]) intraHeader() {
	h, mb := c.h, &c.h.mb
	switch h.header.kind {
	case sliceI:
		context := 3
		if mb.neighbors&hasLeft != 0 && mb.typeLeft[0] != typeI4x4 {
			context++
		}
		if mb.neighbors&hasTop != 0 && mb.typeTop != typeI4x4 {
			context++
		}
		c.intraType([6]int{context, 6, 7, 8, 9, 10})
	case sliceP:
		c.decideOnce(14, 1)
		c.intraType([6]int{17, 18, 19, 19, 20, 20})
	default:
		c.decideOnce(30, 1)
		c.decideOnce(31, 1)
		c.decide(32, 1)
		c.decide(32, 0)
		c.decide(32, 1)
		c.intraType([6]int{32, 33, 34, 34, 35, 35})
	}
	if mb.kind == typeIPCM {
		return
	}
	if mb.kind != typeI16x16 {
		if h.pps.transform8x8 {
			c.transformSize()
		}
		for i := 0; i < 16; i += 1 + 3*toInt(mb.largeTransform) {
			c.blockMode(i, mb.cache.modes[cacheIndex[i]])
		}
	}
	if h.hasSmallChroma() {
		c.chromaMode()
	}
}

// headerP codes the type, the references and the vectors of a macroblock in a P slice.
func (c *cabacCoder[P]) headerP() {
	mb := &c.h.mb
	switch mb.kind {
	case typePL0:
		c.decideOnce(14, 0)
		second := 0
		switch mb.partition {
		case part16x16:
			c.decideOnce(15, 0)
			c.decideOnce(16, 0)
		case part16x8:
			c.decideOnce(15, 1)
			c.decideOnce(17, 1)
			second = 8
		default:
			c.decideOnce(15, 1)
			c.decideOnce(17, 0)
			second = 4
		}
		c.reference(0, 0)
		if second != 0 {
			c.reference(0, second)
		}
		codePartVectors(c, mb.partition, &usesList[typePL0])
	case typeP8x8:
		c.decideOnce(14, 0)
		c.decideOnce(15, 0)
		c.decideOnce(16, 1)
		for _, part := range mb.subPartitions {
			c.subPartitionP(part)
		}
		for i := range 4 {
			c.reference(0, 4*i)
		}
		for i, part := range mb.subPartitions {
			codeSubVectors(c, part, i)
		}
	default:
		c.intraHeader()
	}
}

// headerB codes the type, the references and the vectors of a macroblock in a B slice.
func (c *cabacCoder[P]) headerB() {
	mb := &c.h.mb
	if mb.kind.intra() {
		c.directFlag(1)
		c.intraHeader()
		return
	}
	if mb.kind == typeBDirect {
		c.directFlag(0)
		return
	}
	c.directFlag(1)
	if mb.kind == typeB8x8 {
		c.decideOnce(30, 1)
		c.decideOnce(31, 1)
		c.decide(32, 1)
		c.decide(32, 1)
		c.decideOnce(32, 1)
		for _, part := range mb.subPartitions {
			c.subPartitionB(part)
		}
		for list := range 2 {
			for i, part := range mb.subPartitions {
				if partitionUsesList[list][part] {
					c.reference(list, 4*i)
				}
			}
		}
		codeVectorsB(c, &mb.subPartitions)
		return
	}

	symbols := int(typeSymbolsB[mb.kind-typeBL0L0][mb.partition-part16x8])
	c.decideOnce(30, symbols&1)
	c.decide(32-symbols&1, symbols>>1&1)
	if symbols >>= 2; symbols != 1 {
		for range 3 {
			c.decide(32, symbols&1)
			symbols >>= 1
		}
		if symbols != 1 {
			c.decideOnce(32, symbols&1)
		}
	}
	uses := &usesList[mb.kind]
	for list := range 2 {
		if uses[list][0] {
			c.reference(list, 0)
		}
		if uses[list][1] && mb.partition != part16x16 {
			c.reference(list, 8>>toInt(mb.partition == part8x16))
		}
	}
	codePartVectors(c, mb.partition, uses)
}

// directFlag codes the first symbol of a macroblock in a B slice.
//
// Parameters:
//   - bit: zero if the type is [typeBDirect].
func (c *cabacCoder[P]) directFlag(bit int) {
	mb := &c.h.mb
	context := 27
	if t := mb.typeLeft[0]; mb.neighbors&hasLeft != 0 && t != typeBSkip && t != typeBDirect {
		context++
	}
	if t := mb.typeTop; mb.neighbors&hasTop != 0 && t != typeBSkip && t != typeBDirect {
		context++
	}
	c.decideOnce(context, bit)
}

// codedBlockContext returns the context for the flag that a block has coefficients.
//
// Parameters:
//   - category: the category.
//   - index: the block.
//   - intra: the type of the macroblock is intra. Then a neighbor that is not available has the value one.
func (c *cabacCoder[P]) codedBlockContext(category, index int, intra bool) int {
	cache := &c.h.mb.cache
	var left, top int
	if index >= lumaDC {
		shift := 8 + index - lumaDC
		left, top = cache.patternLeft>>shift&1, cache.patternTop>>shift&1
		if category == catChromaDC && !intra {
			left &= toInt(cache.patternLeft != -1)
			top &= toInt(cache.patternTop != -1)
		}
	} else {
		at := cacheIndex[index]
		mask := uint8(0x7F)
		if intra {
			mask = 0xFF
		}
		left, top = toInt(cache.nonzero[at-1]&mask != 0), toInt(cache.nonzero[at-8]&mask != 0)
	}
	return codedBlockStarts[category] + 2*top + left
}

// residual implements [entropyCoder].
func (c *cabacCoder[P]) residual(category, index int, levels []int32, intra bool) {
	context := c.codedBlockContext(category, index, intra)
	if c.h.mb.cache.nonzero[cacheIndex[index]] == 0 {
		c.decide(context, 0)
		return
	}
	c.decide(context, 1)
	c.levels(category, levels)
}

// levels codes the positions and the levels of a block. The block must have a minimum of one level.
//
// Parameters:
//   - category: the category.
//   - levels: the levels.
func (c *cabacCoder[P]) levels(category int, levels []int32) {
	if category == catChromaDC && len(levels) == 8 {
		category = tallChromaCategory
	}
	contexts := &contextsFor[toInt(c.h.mb.interlaced)][category]
	if c.counting {
		c.countLevels(contexts, levels)
		return
	}
	last := lastNonzero(levels)
	end := len(levels) - 1
	for i, v := range levels[:min(last+1, end)] {
		c.decide(int(contexts.significant[i&63]), toInt(v != 0))
		if v != 0 {
			c.decide(int(contexts.last[i&63]), toInt(i == last))
		}
	}
	node := uint8(0)
	for i := last; i >= 0; i-- {
		if levels[i] != 0 {
			node = c.level(contexts, node, int(levels[i]))
		}
	}
}

// countLevels counts the bits of a block. It codes the positions and the levels together. If a block uses a context for more
// than one position, the result is not exact. The difference is small and the function is faster.
//
// Parameters:
//   - contexts: the contexts of the category.
//   - levels: the levels.
func (c *cabacCoder[P]) countLevels(contexts *residualContexts, levels []int32) {
	last := lastNonzero(levels)
	if last < len(levels)-1 {
		c.decide(int(contexts.significant[last&63]), 1)
		c.decide(int(contexts.last[last&63]), 1)
	}
	node := c.level(contexts, 0, int(levels[last]))
	for i := last - 1; i >= 0; i-- {
		if levels[i] == 0 {
			c.decide(int(contexts.significant[i&63]), 0)
			continue
		}
		c.decide(int(contexts.significant[i&63]), 1)
		c.decide(int(contexts.last[i&63]), 0)
		node = c.level(contexts, node, int(levels[i]))
	}
}

// level codes a level and returns the next node.
//
// Parameters:
//   - contexts: the contexts of the category.
//   - node: the node.
//   - v: the level. It must not be zero.
func (c *cabacCoder[P]) level(contexts *residualContexts, node uint8, v int) uint8 {
	size := abs(v)
	first := contexts.level + int(firstLevelContexts[node&7])
	if size > 1 {
		c.decide(first, 1)
		c.ones(contexts.level+int(contexts.greater[node&7]), min(size, 15)-2, size < 15)
		if size >= 15 {
			c.exponential(0, size-15)
		}
		node = nodesAfterGreater[node&7]
	} else {
		c.decide(first, 0)
		node = nodesAfterOne[node&7]
	}
	c.bypass(toInt(v < 0))
	return node
}

// luma8 implements [entropyCoder].
func (c *cabacCoder[P]) luma8(index int, intra bool) {
	h := c.h
	if h.mb.lumaPattern>>index&1 == 0 {
		return
	}
	for plane := range h.lumaPlanes() {
		c.lumaBlock(plane, index, intra)
	}
}

// lumaBlock codes the coefficients of a block of 8x8 pixels.
//
// Parameters:
//   - plane: the plane.
//   - index: the index of the block, from 0 to 3.
//   - intra: the type of the macroblock is intra.
func (c *cabacCoder[P]) lumaBlock(plane, index int, intra bool) {
	h := c.h
	at := 16*plane + 4*index
	switch {
	case !h.mb.largeTransform:
		for i := at; i < at+4; i++ {
			c.residual(planeCategory[catLuma4x4][plane], i, h.dct.small[i][:], intra)
		}
	case h.lumaPlanes() == 3:
		c.residual(planeCategory[catLuma8x8][plane], at, h.dct.large[4*plane+index][:], intra)
	default:
		c.levels(catLuma8x8, h.dct.large[index][:])
	}
}

// hideSmallNeighbors removes the counts of the neighbors that do not have the 8x8 transform. Only the format 4:4:4 needs this.
func (c *cabacCoder[P]) hideSmallNeighbors() {
	mb := &c.h.mb
	small := func(at int) bool { return !mb.largeTransforms[at] && mb.patterns[at]&0x1000 == 0 }
	for plane := range 3 {
		first := int(cacheIndex[16*plane])
		if mb.neighbors&hasLeft != 0 {
			for i := range 4 {
				if small(mb.left[i>>1]) {
					mb.cache.nonzero[first-1+8*i] = 0
				}
			}
		}
		if mb.neighbors&hasTop != 0 && small(mb.top) {
			clear(mb.cache.nonzero[first-8 : first-4])
		}
	}
}

// macroblock implements [entropyCoder].
func (c *cabacCoder[P]) macroblock() {
	h, mb := c.h, &c.h.mb
	var start, header int
	if !c.counting {
		start = c.position()
		if h.needsFieldFlag() {
			c.fieldFlag()
		}
	}
	switch h.header.kind {
	case sliceP:
		c.headerP()
	case sliceB:
		c.headerB()
	default:
		c.intraHeader()
	}
	if !c.counting {
		header = c.position()
		h.stat.vectorBits += header - start
		if mb.kind == typeIPCM {
			w := bitWriter{}
			h.rawMacroblock(&w)
			c.data = append(c.data, w.Bytes()...)
			c.start()
		} else {
			c.coefficients()
		}
		h.stat.textureBits += c.position() - header
		return
	}
	c.coefficients()
}

// coefficients codes the pattern, the quantizer and the coefficients of a macroblock.
func (c *cabacCoder[P]) coefficients() {
	h, mb := c.h, &c.h.mb
	small := h.hasSmallChroma()
	if mb.kind != typeI16x16 {
		c.lumaPattern()
		if small {
			c.chromaPattern()
		}
	}
	if mb.lumaPattern != 0 && h.transform8x8Allowed() {
		c.transformSize()
	}
	if mb.lumaPattern == 0 && !(small && mb.chromaPattern != 0) && mb.kind != typeI16x16 {
		return
	}
	intra := mb.kind.intra()
	c.quantizerChange()
	if mb.kind == typeI16x16 {
		for plane := range h.lumaPlanes() {
			c.residual(planeCategory[catLumaDC][plane], lumaDC+plane, h.dct.means16[plane][:], true)
			if mb.lumaPattern != 0 {
				for i := 16 * plane; i < 16*plane+16; i++ {
					c.residual(planeCategory[catLumaAC][plane], i, h.dct.small[i][1:], true)
				}
			}
		}
	} else {
		counts := mb.cache.nonzero
		if mb.largeTransform && h.lumaPlanes() == 3 {
			c.hideSmallNeighbors()
		}
		for plane := range h.lumaPlanes() {
			for blocks := uint(mb.lumaPattern); blocks != 0; blocks &= blocks - 1 {
				c.lumaBlock(plane, bits.TrailingZeros(blocks), intra)
			}
		}
		mb.cache.nonzero = counts
	}
	if small {
		h.codeChroma(c, intra)
	}
}
