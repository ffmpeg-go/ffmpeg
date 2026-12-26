// Macroblocks with the variable-length codes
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

// Ported to Go from encoder/cavlc.c, encoder/rdo.c and common/vlc.c in x264 core 165, commit b35605ac.

package x264

import (
	"math/bits"
	"sync"
)

// levelRange is the number of levels that have an entry in the table of codes.
const levelRange = 128

// levelCode is the code of a level.
type levelCode struct {
	bits uint16
	size uint8
	next uint8 // The length of the suffix for the next level.
}

// variableCodes has the tables for the codes with a variable length.
type variableCodes struct {
	levels [7][levelRange]levelCode // The indexes are the length of the suffix, and the level plus half the range.
	runs   [1 << 16]uint32          // The codes for the zeros between the levels. The index has a bit for each level that is not zero.
}

// newVariableCodes returns the tables. It calculates them one time.
var newVariableCodes = sync.OnceValue(func() *variableCodes {
	t := &variableCodes{}
	for suffix := range t.levels {
		for i := range t.levels[suffix] {
			t.levels[suffix][i] = newLevelCode(suffix, i-levelRange/2)
		}
	}
	for i := 2; i < len(t.runs); i++ {
		mask := uint32(i)
		total := bits.OnesCount32(mask)
		zeros := bits.Len32(mask) - total
		mask <<= bits.LeadingZeros32(mask) + 1
		size, value := 0, uint32(0)
		for ; total > 1 && zeros > 0; total-- {
			run := bits.LeadingZeros32(mask)
			c := zeroRuns[min(zeros, 7)-1][run]
			size += int(c.size)
			value = value<<c.size | uint32(c.bits)
			zeros -= run
			mask <<= run + 1
		}
		t.runs[i] = value<<5 | uint32(size)
	}
	return t
})

// levelNumber returns the number that the stream has for a level.
//
// Parameters:
//   - level: the level.
func levelNumber(level int) int {
	switch {
	case level > 0:
		return 2*level - 2
	case level < 0:
		return -2*level - 1
	}
	return 0
}

// newLevelCode returns the code of a small level.
//
// Parameters:
//   - suffix: the length of the suffix.
//   - level: the level.
func newLevelCode(suffix, level int) (c levelCode) {
	v := levelNumber(level)
	prefix, low := v>>suffix, v&(1<<suffix-1)
	switch {
	case prefix < 14:
		c = levelCode{size: uint8(prefix + 1 + suffix), bits: uint16(1<<suffix + low)}
	case suffix == 0 && v < 30:
		c = levelCode{size: 19, bits: uint16(1<<4 + v - 14)}
	case suffix > 0 && prefix == 14:
		c = levelCode{size: uint8(15 + suffix), bits: uint16(1<<suffix + low)}
	default:
		v -= 15 << suffix
		if suffix == 0 {
			v -= 15
		}
		c = levelCode{size: 28, bits: uint16(1<<12 + v)}
	}
	next := max(suffix, 1)
	if abs(level) > 3<<(next-1) && next < 6 {
		next++
	}
	c.next = uint8(next)
	return c
}

// These are the numbers in the stream for the values of a macroblock.
var (
	// patternNumbers has the numbers for the patterns. The indexes are the chroma, the intra types, and the pattern.
	patternNumbers = [2][2][48]uint8{
		{
			{0, 1, 2, 5, 3, 6, 14, 10, 4, 15, 7, 11, 8, 12, 13, 9},
			{1, 10, 11, 6, 12, 7, 14, 2, 13, 15, 8, 3, 9, 4, 5, 0},
		},
		{
			{
				0, 2, 3, 7, 4, 8, 17, 13, 5, 18, 9, 14, 10, 15, 16, 11,
				1, 32, 33, 36, 34, 37, 44, 40, 35, 45, 38, 41, 39, 42, 43, 19,
				6, 24, 25, 20, 26, 21, 46, 28, 27, 47, 22, 29, 23, 30, 31, 12,
			},
			{
				3, 29, 30, 17, 31, 18, 37, 8, 32, 38, 19, 9, 20, 10, 11, 2,
				16, 33, 34, 21, 35, 22, 39, 4, 36, 40, 23, 5, 24, 6, 7, 1,
				41, 42, 43, 25, 44, 26, 46, 12, 45, 47, 27, 13, 28, 14, 15, 0,
			},
		},
	}

	// typeNumbersB has the numbers for the types in B slices. The indexes are the partition and the type.
	typeNumbersB = [3][9]int{
		{4, 8, 12, 10, 6, 14, 16, 18, 20},
		{5, 9, 13, 11, 7, 15, 17, 19, 21},
		{0: 1, 4: 2, 8: 3},
	}

	subPartitionNumbersP = [4]int{3, 1, 2, 0}
	subPartitionNumbersB = [13]int{10, 4, 5, 1, 11, 6, 7, 2, 12, 8, 9, 3, 0}

	// tokenTables has the table of tokens for each number of coefficients that the decoder expects.
	tokenTables = [17]uint8{0, 0, 1, 1, 2, 2, 2, 2, 3, 3, 3, 3, 3, 3, 3, 3, 3}

	// suffixLimits has the largest level for each length of the suffix. A larger level increases the length.
	suffixLimits = [7]int{0, 3, 6, 12, 24, 48, 0xFFFF}
)

// cavlcCoder codes macroblocks with the codes that have a variable length.
type cavlcCoder[P sample] struct {
	h        *coder[P]
	w        *bitWriter
	tables   *variableCodes
	counting bool // The coder writes no data.
	size     int  // The number of bits that the coder counted.
}

// startCount implements [entropyCoder].
func (c *cavlcCoder[P]) startCount() { c.size = 0 }

// counted implements [entropyCoder].
func (c *cavlcCoder[P]) counted() int { return c.size << 8 }

// bits codes the lowest bits of a number.
//
// Parameters:
//   - n: the number of bits.
//   - v: the number.
func (c *cavlcCoder[P]) bits(n int, v uint32) {
	if c.counting {
		c.size += n
		return
	}
	c.w.Bits(n, v)
}

// unsigned codes a number with the exponential Golomb code.
//
// Parameters:
//   - v: the number.
func (c *cavlcCoder[P]) unsigned(v int) {
	if c.counting {
		c.size += unsignedSize(v)
		return
	}
	c.w.unsigned(v)
}

// signed codes a number that can be negative.
//
// Parameters:
//   - v: the number.
func (c *cavlcCoder[P]) signed(v int) {
	if c.counting {
		c.size += signedSize(v)
		return
	}
	c.w.signed(v)
}

// code codes a value from a table.
//
// Parameters:
//   - v: the code.
func (c *cavlcCoder[P]) code(v code) { c.bits(int(v.size), uint32(v.bits)) }

// longLevel codes a level that is not in the table. The function returns the length of the next suffix.
//
// Parameters:
//   - suffix: the length of the suffix.
//   - level: the level.
func (c *cavlcCoder[P]) longLevel(suffix, level int) int {
	v := levelNumber(level)
	if v>>suffix < 15 {
		c.bits(v>>suffix+1+suffix, uint32(1<<suffix+v&(1<<suffix-1)))
	} else {
		v -= 15 << suffix
		if suffix == 0 {
			v -= 15
		}
		prefix := 15
		if v >= 1<<12 {
			// Only the High profiles permit a longer prefix.
			switch {
			case c.h.sps.profile >= profileHigh:
				for v >= 1<<(prefix-3) {
					v -= 1 << (prefix - 3)
					prefix++
				}
			case c.counting:
				c.size += 2000 // The encoder must not select this.
			default:
				c.h.mb.overflow = true // The encoder codes the macroblock again.
			}
		}
		c.bits(prefix+1, 1)
		c.bits(prefix-3, uint32(v&(1<<(prefix-3)-1)))
	}
	suffix = max(suffix, 1)
	if abs(level) > suffixLimits[suffix] {
		suffix++
	}
	return suffix
}

// level codes a level and returns the length of the next suffix.
//
// Parameters:
//   - suffix: the length of the suffix.
//   - level: the level.
//   - coded: the level for the code. It can be smaller by one than the level.
func (c *cavlcCoder[P]) level(suffix, level, coded int) int {
	if i := level + levelRange/2; uint(i) < levelRange {
		v := c.tables.levels[suffix][coded+levelRange/2]
		c.bits(int(v.size), uint32(v.bits))
		return int(c.tables.levels[suffix][i].next)
	}
	return c.longLevel(suffix, coded)
}

// levels codes the levels of a block and returns their number. The block must have a minimum of one level.
//
// Parameters:
//   - category: the category.
//   - table: the table of tokens.
//   - levels: the levels.
func (c *cavlcCoder[P]) levels(category, table int, levels []int32) int {
	var r runLevels
	total := r.find(levels)
	zeros := r.last + 1 - total

	// The code has special symbols for a maximum of three levels of one at the end.
	ones, signs := 0, uint32(0)
	for ones < min(total, 3) && abs(int(r.levels[ones])) == 1 {
		signs = signs<<1 | uint32(toInt(r.levels[ones] < 0))
		ones++
	}
	c.code(tokens[table][total-1][ones])
	c.bits(ones, signs)
	suffix := toInt(total > 10 && ones < 3)
	for i := ones; i < total; i++ {
		level := int(r.levels[i])
		coded := level
		if i == ones && ones < 3 {
			// This level cannot be one, thus the code has the level minus one.
			coded -= 1 - 2*toInt(level < 0)
		}
		suffix = c.level(suffix, level, coded)
	}

	if total < len(levels) {
		switch {
		case category != catChromaDC:
			c.code(totalZeros[total-1][zeros])
		case len(levels) == 4:
			c.code(chromaTotalZeros[total-1][zeros])
		default:
			c.code(tallTotalZeros[total-1][zeros])
		}
	}
	run := c.tables.runs[r.mask&0xFFFF]
	c.bits(int(run&31), run>>5)
	return total
}

// residual implements [entropyCoder].
func (c *cavlcCoder[P]) residual(category, index int, levels []int32, _ bool) {
	cache := &c.h.mb.cache
	var table int
	switch {
	case category == catChromaDC:
		table = 4 + toInt(len(levels) == 8)
	case index >= lumaDC:
		table = int(tokenTables[cache.predictNonzero((index-lumaDC)*16)])
	default:
		table = int(tokenTables[cache.predictNonzero(index)])
	}
	count := &cache.nonzero[cacheIndex[index]]
	if *count == 0 {
		c.code(emptyTokens[table])
		return
	}
	*count = uint8(c.levels(category, table, levels))
}

// quantizerChange codes the change of the quantizer.
func (c *cavlcCoder[P]) quantizerChange() {
	mb := &c.h.mb
	counts := &mb.cache.nonzero
	empty := mb.lumaPattern|mb.chromaPattern == 0 &&
		counts[cacheIndex[lumaDC]]|counts[cacheIndex[chromaDC]]|counts[cacheIndex[chromaDC+1]] == 0
	difference := c.h.quantizerDifference(empty, c.counting)
	most := maxQuantizerSpec[P]()
	if difference < -(most+1)/2 {
		difference += most + 1
	} else if difference > most/2 {
		difference -= most + 1
	}
	c.signed(difference)
}

// vector implements [entropyCoder].
func (c *cavlcCoder[P]) vector(list, index, width, _ int) {
	expected := c.h.predictVector(list, index, width)
	actual := c.h.mb.cache.vectors[list][cacheIndex[index]]
	c.signed(int(actual[0]) - int(expected[0]))
	c.signed(int(actual[1]) - int(expected[1]))
}

// subPartitionP implements [entropyCoder].
func (c *cavlcCoder[P]) subPartitionP(part partition) { c.unsigned(subPartitionNumbersP[part]) }

// interleave divides the coefficients of an 8x8 block, because this code has only blocks of 4x4 coefficients.
//
// Parameters:
//   - plane: the plane.
//   - index: the index of the block, from 0 to 3.
func (c *cavlcCoder[P]) interleave(plane, index int) {
	h := c.h
	at := 16*plane + 4*index
	if counts := h.mb.cache.nonzero[cacheIndex[at]:]; h.mb.largeTransform && counts[0] != 0 {
		interleaveCoefficients(h.dct.small[at:], &h.dct.large[4*plane+index], counts)
	}
}

// luma8 implements [entropyCoder].
func (c *cavlcCoder[P]) luma8(index int, _ bool) {
	for plane := range c.h.lumaPlanes() {
		c.interleave(plane, index)
		if c.h.mb.lumaPattern>>index&1 != 0 {
			c.lumaBlock(plane, index)
		}
	}
}

// lumaBlock codes the coefficients of a block of 8x8 pixels.
//
// Parameters:
//   - plane: the plane.
//   - index: the index of the block, from 0 to 3.
func (c *cavlcCoder[P]) lumaBlock(plane, index int) {
	at := 16*plane + 4*index
	for i := at; i < at+4; i++ {
		c.residual(catLuma4x4, i, c.h.dct.small[i][:], false)
	}
}

// blockMode implements [entropyCoder].
func (c *cavlcCoder[P]) blockMode(index int, mode int8) {
	expected := c.h.mb.cache.predictMode4(index)
	switch mode = codedMode(mode); {
	case mode == expected:
		c.bits(1, 1)
	case mode > expected:
		c.bits(4, uint32(mode-1))
	default:
		c.bits(4, uint32(mode))
	}
}

// intraPattern implements [entropyCoder].
func (c *cavlcCoder[P]) intraPattern() {
	mb := &c.h.mb
	c.unsigned(int(patternNumbers[toInt(c.h.chromaFormat() != chroma444)][1][mb.chromaPattern<<4|mb.lumaPattern]))
}

// chromaPrediction implements [entropyCoder].
func (c *cavlcCoder[P]) chromaPrediction() { c.unsigned(int(codedChromaMode[c.h.mb.chromaMode])) }

// intraHeader codes the type and the modes of an intra macroblock.
//
// Parameters:
//   - offset: the number of the first intra type in this type of slice.
func (c *cavlcCoder[P]) intraHeader(offset int) {
	h, mb := c.h, &c.h.mb
	if mb.kind == typeI16x16 {
		c.unsigned(offset + 1 + int(codedMode16[mb.mode16]) + 4*mb.chromaPattern + 12*toInt(mb.lumaPattern != 0))
	} else {
		c.unsigned(offset)
		if h.pps.transform8x8 {
			c.bits(1, uint32(toInt(mb.largeTransform)))
		}
		for i := 0; i < 16; i += 1 + 3*toInt(mb.kind == typeI8x8) {
			c.blockMode(i, mb.cache.modes[cacheIndex[i]])
		}
	}
	if h.hasSmallChroma() {
		c.chromaPrediction()
	}
}

// reference codes the reference of a block. The function does nothing if the list has only one picture.
//
// Parameters:
//   - list: the list.
//   - index: the block.
func (c *cavlcCoder[P]) reference(list, index int) {
	mb := &c.h.mb
	switch v := int(mb.cache.reference[list][cacheIndex[index]]); mb.pic.referenceCounts[list] {
	case 0, 1:
	case 2:
		c.bits(1, uint32(1^v))
	default:
		c.unsigned(v)
	}
}

// headerP codes the type, the references and the vectors of a macroblock in a P slice.
func (c *cavlcCoder[P]) headerP() {
	mb := &c.h.mb
	switch mb.kind {
	case typePL0:
		switch mb.partition {
		case part16x16:
			c.bits(1, 1)
			c.reference(0, 0)
		case part16x8:
			c.unsigned(1)
			c.reference(0, 0)
			c.reference(0, 8)
		default:
			c.unsigned(2)
			c.reference(0, 0)
			c.reference(0, 4)
		}
		codePartVectors(c, mb.partition, &usesList[typePL0])
	case typeP8x8:
		all := int8(0)
		for i := range 4 {
			all |= mb.cache.reference[0][cacheIndex[4*i]]
		}
		c.unsigned(3 + toInt(all == 0))
		if c.h.param.Analysis.Inter&PartitionP4x4 != 0 {
			for _, part := range mb.subPartitions {
				c.subPartitionP(part)
			}
		} else {
			c.bits(4, 0xF)
		}
		if all != 0 {
			for i := range 4 {
				c.reference(0, 4*i)
			}
		}
		for i, part := range mb.subPartitions {
			codeSubVectors(c, part, i)
		}
	default:
		c.intraHeader(5)
	}
}

// headerB codes the type, the references and the vectors of a macroblock in a B slice.
func (c *cavlcCoder[P]) headerB() {
	mb := &c.h.mb
	switch kind := mb.kind; {
	case kind.intra():
		c.intraHeader(23)
	case kind == typeBDirect:
		c.bits(1, 1)
	case kind == typeB8x8:
		c.unsigned(22)
		for _, part := range mb.subPartitions {
			c.unsigned(subPartitionNumbersB[part])
		}
		for list := range 2 {
			for i, part := range mb.subPartitions {
				if partitionUsesList[list][part] {
					c.reference(list, 4*i)
				}
			}
		}
		codeVectorsB(c, &mb.subPartitions)
	default:
		c.unsigned(typeNumbersB[mb.partition-part16x8][kind-typeBL0L0])
		uses := &usesList[kind]
		for list := range 2 {
			if uses[list][0] {
				c.reference(list, 0)
			}
			if uses[list][1] && mb.partition != part16x16 {
				c.reference(list, 12)
			}
		}
		codePartVectors(c, mb.partition, uses)
	}
}

// macroblock implements [entropyCoder].
func (c *cavlcCoder[P]) macroblock() {
	h, mb := c.h, &c.h.mb
	start := c.position()
	if h.needsFieldFlag() {
		c.bits(1, uint32(toInt(mb.interlaced)))
		if !c.counting {
			mb.fieldFlag = mb.interlaced
		}
	}
	if mb.kind == typeIPCM {
		c.unsigned([3]int{sliceP: 5, sliceB: 23, sliceI: 0}[h.header.kind] + 25)
		header := c.position()
		c.w.Align()
		h.rawMacroblock(c.w)
		h.stat.vectorBits += header - start
		h.stat.textureBits += c.position() - header
		return
	}
	switch h.header.kind {
	case sliceP:
		c.headerP()
	case sliceB:
		c.headerB()
	default:
		c.intraHeader(0)
	}
	header := c.position()
	c.coefficients()
	if !c.counting {
		h.stat.vectorBits += header - start
		h.stat.textureBits += c.position() - header
	}
}

// position returns the number of bits in the unit. It is zero if the coder only counts the bits.
func (c *cavlcCoder[P]) position() int {
	if c.counting {
		return 0
	}
	return c.w.Len()
}

// coefficients codes the pattern, the quantizer and the coefficients of a macroblock.
func (c *cavlcCoder[P]) coefficients() {
	h, mb := c.h, &c.h.mb
	if mb.kind != typeI16x16 {
		numbers := &patternNumbers[toInt(h.hasSmallChroma())][toInt(mb.kind.intra())]
		c.unsigned(int(numbers[mb.chromaPattern<<4|mb.lumaPattern]))
	}
	if mb.lumaPattern != 0 && h.transform8x8Allowed() {
		c.bits(1, uint32(toInt(mb.largeTransform)))
	}
	switch {
	case mb.kind == typeI16x16:
		c.quantizerChange()
		for plane := range h.lumaPlanes() {
			c.residual(catLumaDC, lumaDC+plane, h.dct.means16[plane][:], true)
			if mb.lumaPattern != 0 {
				for i := 16 * plane; i < 16*plane+16; i++ {
					c.residual(catLumaAC, i, h.dct.small[i][1:], true)
				}
			}
		}
	case mb.lumaPattern|mb.chromaPattern != 0:
		c.quantizerChange()
		for plane := range h.lumaPlanes() {
			for i := range 4 {
				c.interleave(plane, i)
			}
			for blocks := uint(mb.lumaPattern); blocks != 0; blocks &= blocks - 1 {
				c.lumaBlock(plane, bits.TrailingZeros(blocks))
			}
		}
	}
	h.codeChroma(c, false)
}
