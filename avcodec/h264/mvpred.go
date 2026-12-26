// Prediction of motion vectors in H.264
// Copyright (c) 2003 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libavcodec/h264_mvpred.h in FFmpeg 9.1.

package h264

import "github.com/avsuite-go/ffmpeg/avcodec/intra"

// leftRowSets has the rows in the left macroblock for each combination of fields and frames.
var leftRowSets = [4][4]uint8{
	{0, 1, 2, 3},
	{2, 2, 3, 3}, // The lower half of a macroblock from fields is adjacent to a frame.
	{0, 0, 1, 1}, // The upper half is adjacent to it.
	{0, 2, 0, 2}, // Two macroblocks from frames are adjacent to a field.
}

// middle returns the middle one of three values.
//
// Parameters:
//   - a, b, c: the values.
func middle(a, b, c int16) int16 { return max(min(a, b), min(max(a, b), c)) }

// middleVector returns the middle values of three vectors.
//
// Parameters:
//   - a, b, c: the vectors.
func middleVector(a, b, c vector) vector {
	return vector{middle(a.x, b.x, c.x), middle(a.y, b.y, c.y)}
}

// diagonal returns the vector and the reference of the block at the top right of a part. If that block is not available, it
// returns those of the block at the top left.
//
// Parameters:
//   - at: the position of the first block of the part in the cache.
//   - list: the list of references.
//   - width: the width of the part in blocks.
func (s *slice) diagonal(at, list, width int) (vector, int) {
	reference := s.cache.references[list][at-cacheWidth+width]
	if reference != partNotKnown {
		return s.cache.vectors[list][at-cacheWidth+width], int(reference)
	}
	if s.adaptive && at >= cacheFirst+cacheWidth && at&7 == 4 && s.cache.references[list][cacheFirst-1] != partNotKnown {
		// The caches contain the vectors of the left macroblock only for the rows of the current macroblock. If only one of the
		// two macroblocks is from a field, then the block at the top left is in a different row.
		isField := s.leftType[0].has(typeField)
		if !s.field && isField {
			row := s.y&1*2 + at>>5
			mb := s.leftAt[0] + s.stride + row>>2*s.stride
			if !s.motion.types[mb].uses(list) {
				return vector{}, listNotUsed
			}
			v := s.motion.vectors[list][mb][3+row&3*4]
			return vector{v.x, v.y * 2}, int(s.motion.references[list][mb][1+row&2]) >> 1
		}
		if s.field && !isField {
			mb, row := s.leftAt[boolInt(at >= 36)], at>>2&3
			if !s.motion.types[mb].uses(list) {
				return vector{}, listNotUsed
			}
			v := s.motion.vectors[list][mb][3+row*4]
			return vector{v.x, v.y / 2}, int(s.motion.references[list][mb][1+row&2]) * 2
		}
	}
	return s.cache.vectors[list][at-cacheWidth-1], int(s.cache.references[list][at-cacheWidth-1])
}

// predictVector returns the prediction for the vector of a part.
//
// Parameters:
//   - at: the position of the first block of the part in the cache.
//   - width: the width of the part in blocks.
//   - list: the list of references.
//   - reference: the reference of the part.
func (s *slice) predictVector(at, width, list, reference int) vector {
	top, left := int(s.cache.references[list][at-cacheWidth]), int(s.cache.references[list][at-1])
	a, b := s.cache.vectors[list][at-1], s.cache.vectors[list][at-cacheWidth]
	c, corner := s.diagonal(at, list, width)
	return chooseVector(a, b, c, left, top, corner, reference)
}

// chooseVector selects a prediction from three vectors.
//
// Parameters:
//   - a, b, c: the vectors at the left side, at the top, and at the corner.
//   - left, top, corner: their references.
//   - reference: the reference of the part.
func chooseVector(a, b, c vector, left, top, corner, reference int) vector {
	switch boolInt(corner == reference) + boolInt(top == reference) + boolInt(left == reference) {
	case 0:
		if top == partNotKnown && corner == partNotKnown && left != partNotKnown {
			return a
		}
	case 1:
		switch reference {
		case left:
			return a
		case top:
			return b
		}
		return c
	}
	return middleVector(a, b, c)
}

// predictHalf returns the prediction for the vector of one half of a macroblock.
//
// Parameters:
//   - wide: the part has 16x8 samples. If not, it has 8x16 samples.
//   - part: the first or the second half.
//   - list: the list of references.
//   - reference: the reference of the part.
func (s *slice) predictHalf(wide bool, part, list, reference int) vector {
	references, vectors := &s.cache.references[list], &s.cache.vectors[list]
	if wide {
		at := cacheFirst + part*2*cacheWidth
		from := at - cacheWidth
		if part == 1 {
			from = at - 1
		}
		if int(references[from]) == reference {
			return vectors[from]
		}
		return s.predictVector(at, 4, list, reference)
	}
	at := cacheFirst + part*2
	if part == 0 {
		if int(references[at-1]) == reference {
			return vectors[at-1]
		}
	} else if v, corner := s.diagonal(at, list, 2); corner == reference {
		return v
	}
	return s.predictVector(at, 2, list, reference)
}

// scaled changes a vector and a reference from a different macroblock if only one of the macroblocks is from a field.
//
// Parameters:
//   - v: the vector.
//   - reference: the reference.
//   - t: the type of the other macroblock.
func (s *slice) scaled(v vector, reference int, t blockType) (vector, int) {
	if s.adaptive && s.field != t.has(typeField) {
		if s.field {
			return vector{v.x, v.y / 2}, reference * 2
		}
		return vector{v.x, v.y * 2}, reference >> 1
	}
	return v, reference
}

// predictSkipped calculates the vector of a macroblock that has no data in a slice with one list. It fills the caches of
// the vectors and the references.
func (s *slice) predictSkipped() {
	m := s.motion
	fillCache(s.cache.references[0][cacheFirst:], 4, 4, 0)
	// look returns the data of one neighbor.
	look := func(t blockType, mb, row, column int) (vector, int) {
		switch {
		case t.uses(0):
			v := m.vectors[0][mb][row*4+column]
			return s.scaled(v, int(m.references[0][mb][row&2+column>>1]), t)
		case t != 0:
			return vector{}, listNotUsed
		}
		return vector{}, partNotKnown
	}
	var result vector
	a, left := look(s.leftType[0], s.leftAt[0], int(s.leftRows[0]), 3)
	b, top := look(s.topType, s.topAt, 3, 0)
	still := left == 0 && a == vector{} || top == 0 && b == vector{}
	if !still && left != partNotKnown && top != partNotKnown {
		c, corner := look(s.topRightType, s.topRightAt, 3, 0)
		if corner == partNotKnown {
			c, corner = look(s.topLeftType, s.topLeftAt, s.topLeftRow, 3)
		}
		result = chooseVector(a, b, c, left, top, corner, 0)
	}
	fillCache(s.cache.vectors[0][cacheFirst:], 4, 4, result)
}

// predictMode returns the prediction for the mode of a block of 4x4 or 8x8 samples.
//
// Parameters:
//   - at: the position of the block in the cache.
func (s *slice) predictMode(at int) int8 {
	mode := min(s.cache.modes[at-1], s.cache.modes[at-cacheWidth])
	if mode < 0 {
		return intra.Mean
	}
	return mode
}

// storeModes keeps the prediction modes for the subsequent macroblocks.
func (s *slice) storeModes() {
	to, from := &s.modes[s.mb], &s.cache.modes
	copy(to[:4], from[4+4*cacheWidth:])
	for i := range 3 {
		to[4+i] = from[7+(3-i)*cacheWidth]
	}
}

// storeCounts keeps the numbers of coefficients for the subsequent macroblocks and for the deblocking filter.
func (s *slice) storeCounts() {
	to, from := &s.counts[s.mb], &s.cache.counts
	for plane := range 3 {
		rows := 4
		if plane > 0 && s.sps.ChromaFormat < 2 {
			rows = 2
		}
		for y := range rows {
			*(*[4]uint8)(to[plane*16+y*4:]) = *(*[4]uint8)(from[cacheFirst+(plane*5+y)*cacheWidth:])
		}
	}
}

// storeMotion keeps the vectors and the references of a macroblock with motion. The type of a macroblock shows if it has
// them, thus the tables can contain old values for the other macroblocks.
//
// Parameters:
//   - t: the type of the macroblock.
func (s *slice) storeMotion(t blockType) {
	for list := range 2 {
		if !t.uses(list) {
			if list == 0 {
				s.motion.references[list][s.mb] = [4]int8{listNotUsed, listNotUsed, listNotUsed, listNotUsed}
			}
			continue
		}
		to, from := &s.motion.vectors[list][s.mb], &s.cache.vectors[list]
		for y := range 4 {
			*(*[4]vector)(to[y*4:]) = *(*[4]vector)(from[cacheFirst+y*cacheWidth:])
		}
		references := &s.cache.references[list]
		s.motion.references[list][s.mb] = [4]int8{
			references[cacheFirst], references[cacheFirst+2],
			references[cacheFirst+2*cacheWidth], references[cacheFirst+2*cacheWidth+2],
		}
		if s.pps.Arithmetic {
			kept, cache := &s.differences[list][s.mb], &s.cache.differences[list]
			if t.has(typeSkip) {
				*kept = [8]difference{}
				continue
			}
			*(*[4]difference)(kept[:]) = *(*[4]difference)(cache[cacheFirst+3*cacheWidth:])
			for i := range 3 {
				kept[4+i] = cache[cacheFirst+3+(2-i)*cacheWidth]
			}
		}
	}
	if s.kind == bidirectionalSlice && s.pps.Arithmetic && t.has(type8x8) {
		for i := 1; i < 4; i++ {
			s.directs[s.mb][i] = uint8(s.quarters[i] >> 1)
		}
	}
}

// findNeighbors calculates the positions of the macroblocks around the current one.
//
// Parameters:
//   - t: the type of the macroblock. Only the property for fields is necessary.
func (s *slice) findNeighbors(t blockType) {
	types, stride := s.motion.types, s.stride
	top := s.mb - stride
	if s.field {
		top -= stride
	}
	n := neighbors{
		topLeftAt: top - 1, topAt: top, topRightAt: top + 1, leftAt: [2]int{s.mb - 1, s.mb - 1},
		leftRows: &leftRowSets[0], topLeftRow: 3,
	}
	if s.adaptive {
		field := t.has(typeField)
		differ := field != types[s.mb-1].has(typeField)
		if s.y&1 == 1 {
			if differ {
				n.leftAt = [2]int{s.mb - stride - 1, s.mb - stride - 1}
				if field {
					n.leftAt[1] += stride
					n.leftRows = &leftRowSets[3]
				} else {
					n.topLeftAt += stride
					n.topLeftRow = 1
					n.leftRows = &leftRowSets[1]
				}
			}
		} else {
			if field {
				for _, at := range []*int{&n.topLeftAt, &n.topAt, &n.topRightAt} {
					if !types[*at].has(typeField) {
						*at += stride
					}
				}
			}
			if differ {
				if field {
					n.leftAt[1] += stride
					n.leftRows = &leftRowSets[3]
				} else {
					n.leftRows = &leftRowSets[2]
				}
			}
		}
	}
	// A macroblock from a different slice is not available.
	if s.owner[n.topLeftAt] == s.number {
		n.topLeftType = types[n.topLeftAt]
	}
	if s.owner[n.topAt] == s.number {
		n.topType = types[n.topAt]
	}
	if s.owner[n.topRightAt] == s.number {
		n.topRightType = types[n.topRightAt]
	}
	if s.owner[n.leftAt[0]] == s.number {
		n.leftType = [2]blockType{types[n.leftAt[0]], types[n.leftAt[1]]}
	}
	s.neighbors = n
}

// fillCaches gets the data of the neighbors that the decoder needs to read a macroblock.
//
// Parameters:
//   - t: the type of the macroblock.
func (s *slice) fillCaches(t blockType) {
	if !t.has(typeSkip) {
		if t.has(typeIntra) {
			s.findSamples(t)
		}
		s.fillCounts(t)
		if s.pps.Arithmetic {
			s.topCoded, s.leftCoded = 0x00F, 0x00F
			if t.has(typeIntra) {
				s.topCoded, s.leftCoded = 0x7CF, 0x7CF
			}
			if s.topType != 0 {
				s.topCoded = int(s.coded[s.topAt])
			}
			if s.leftType[0] != 0 {
				upper, lower := int(s.coded[s.leftAt[0]]), int(s.coded[s.leftAt[1]])
				s.leftCoded = upper&0x7F0 | upper>>(s.leftRows[0]&^1)&2 | lower>>(s.leftRows[2]&^1)&2<<2
			}
		}
	}
	if t.has(typeInter) || t.has(typeDirect) && s.directSpatial {
		for list := range s.listCount {
			if t.uses(list) {
				s.fillVectors(t, list)
			}
		}
	}
	s.largeNeighbors = boolInt(s.topType.has(typeLarge)) + boolInt(s.leftType[0].has(typeLarge))
}

// findSamples finds the samples around the macroblock that a prediction from the same picture can use. Each block of 4x4
// samples has one bit in a mask, and the first block has the highest bit.
//
// Parameters:
//   - t: the type of the macroblock.
func (s *slice) findSamples(t blockType) {
	usable := ^blockType(0)
	if s.pps.ConstrainedIntra {
		usable = typeIntra
	}
	s.hasTopLeft, s.hasTop, s.hasLeft, s.hasTopRight = 0xFFFF, 0xFFFF, 0xFFFF, 0xEEEA
	if !s.topType.has(usable) {
		s.hasTopLeft, s.hasTop, s.hasTopRight = 0xB3FF, 0x33FF, 0x26EA
	}
	if t.has(typeField) != s.leftType[0].has(typeField) {
		if t.has(typeField) {
			if !s.leftType[0].has(usable) {
				s.hasTopLeft &= 0xDFFF
				s.hasLeft &= 0x5FFF
			}
			if !s.leftType[1].has(usable) {
				s.hasTopLeft &= 0xFF5F
				s.hasLeft &= 0xFF5F
			}
		} else if other := s.motion.types[s.leftAt[0]+s.stride]; !other.has(usable) || !s.leftType[0].has(usable) {
			s.hasTopLeft &= 0xDF5F
			s.hasLeft &= 0x5F5F
		}
	} else if !s.leftType[0].has(usable) {
		s.hasTopLeft &= 0xDF5F
		s.hasLeft &= 0x5F5F
	}
	if !s.topLeftType.has(usable) {
		s.hasTopLeft &= 0x7FFF
	}
	if !s.topRightType.has(usable) {
		s.hasTopRight &= 0xFBFF
	}
	if !t.has(typeIntra4x4) {
		return
	}

	// other returns the mode for a neighbor that has no modes.
	other := func(neighbor blockType) int8 {
		if neighbor.has(usable) {
			return intra.Mean
		}
		return -1
	}
	modes := &s.cache.modes
	if s.topType.has(typeIntra4x4) {
		copy(modes[4:8], s.modes[s.topAt][:4])
	} else {
		fillCache(modes[4:], 4, 1, other(s.topType))
	}
	for i, left := range s.leftType {
		at := 3 + cacheWidth*(1+2*i)
		if left.has(typeIntra4x4) {
			from := &s.modes[s.leftAt[i]]
			modes[at], modes[at+cacheWidth] = from[6-s.leftRows[2*i]], from[6-s.leftRows[2*i+1]]
		} else {
			mode := other(left)
			modes[at], modes[at+cacheWidth] = mode, mode
		}
	}
}

// fillCounts gets the numbers of coefficients from the blocks around the macroblock.
//
// Parameters:
//   - t: the type of the macroblock.
func (s *slice) fillCounts(t blockType) {
	cache := &s.cache.counts
	usable, excluded := ^blockType(0), uint8(countNotKnown)
	if s.partitioned && s.pps.ConstrainedIntra && t.has(typeIntra) {
		// The other partitions of the slice can be absent. Thus the standard does not permit the decoder to use the numbers of a
		// macroblock with motion. The reference decoder uses zero for these numbers.
		usable = typeIntra
		if s.countsAreZero {
			excluded = 0
		}
	}
	// empty returns the number for a neighbor without a known number.
	empty := func(neighbor blockType) uint8 {
		switch {
		case s.pps.Arithmetic && !t.has(typeIntra):
			return 0
		case neighbor != 0:
			return excluded
		}
		return countNotKnown
	}
	format := s.sps.ChromaFormat
	if s.topType.has(usable) {
		from, last := &s.counts[s.topAt], 1
		if format >= 2 {
			last = 3
		}
		*(*[4]uint8)(cache[4:]) = *(*[4]uint8)(from[12:])
		*(*[4]uint8)(cache[4+5*cacheWidth:]) = *(*[4]uint8)(from[16+4*last:])
		*(*[4]uint8)(cache[4+10*cacheWidth:]) = *(*[4]uint8)(from[32+4*last:])
	} else {
		value := empty(s.topType)
		for plane := range 3 {
			fillCache(cache[4+plane*5*cacheWidth:], 4, 1, value)
		}
	}
	for i, left := range s.leftType {
		at := 3 + cacheWidth*(1+2*i)
		if !left.has(usable) {
			value := empty(left)
			for plane := range 3 {
				fillCache(cache[at+plane*5*cacheWidth:], 1, 2, value)
			}
			continue
		}
		from := &s.counts[s.leftAt[i]]
		upper, lower := 4*s.leftRows[2*i], 4*s.leftRows[2*i+1]
		cache[at], cache[at+cacheWidth] = from[3+upper], from[3+lower]
		switch format {
		case 3:
			cache[at+5*cacheWidth], cache[at+6*cacheWidth] = from[19+upper], from[19+lower]
			cache[at+10*cacheWidth], cache[at+11*cacheWidth] = from[35+upper], from[35+lower]
		case 2:
			cache[at+5*cacheWidth], cache[at+6*cacheWidth] = from[17+upper], from[17+lower]
			cache[at+10*cacheWidth], cache[at+11*cacheWidth] = from[33+upper], from[33+lower]
		default:
			row := s.leftRows[2*i] >> 1 * 4
			cache[3+(6+i)*cacheWidth], cache[3+(11+i)*cacheWidth] = from[17+row], from[33+row]
		}
	}
}

// fillVectors gets the vectors and the references of the blocks around the macroblock.
//
// Parameters:
//   - t: the type of the macroblock.
//   - list: the list of references.
func (s *slice) fillVectors(t blockType, list int) {
	references, vectors := &s.cache.references[list], &s.cache.vectors[list]
	fromReferences, fromVectors := s.motion.references[list], s.motion.vectors[list]
	// absent returns the reference for a neighbor that does not use the list.
	absent := func(neighbor blockType) int8 {
		if neighbor != 0 {
			return listNotUsed
		}
		return partNotKnown
	}
	// get copies the data of one block.
	get := func(to int, neighbor blockType, mb, row, column int) {
		if neighbor.uses(list) {
			vectors[to] = fromVectors[mb][row*4+column]
			references[to] = fromReferences[mb][row&2+column>>1]
		} else {
			vectors[to] = vector{}
			references[to] = absent(neighbor)
		}
	}

	const above, left = cacheFirst - cacheWidth, cacheFirst - 1
	if s.topType.uses(list) {
		*(*[4]vector)(vectors[above:]) = *(*[4]vector)(fromVectors[s.topAt][12:])
		r := &fromReferences[s.topAt]
		references[above], references[above+1], references[above+2], references[above+3] = r[2], r[2], r[3], r[3]
	} else {
		*(*[4]vector)(vectors[above:]) = [4]vector{}
		fillCache(references[above:], 4, 1, absent(s.topType))
	}
	get(left, s.leftType[0], s.leftAt[0], int(s.leftRows[0]), 3)
	if t.has(type16x8 | type8x8) {
		for i := 1; i < 4; i++ {
			get(left+i*cacheWidth, s.leftType[i>>1], s.leftAt[i>>1], int(s.leftRows[i]), 3)
		}
	}
	get(above+4, s.topRightType, s.topRightAt, 3, 0)
	if references[above+2] < 0 || references[above+4] < 0 {
		get(above-1, s.topLeftType, s.topLeftAt, s.topLeftRow, 3)
	}

	if !t.has(typeSkip | typeDirect) {
		for _, at := range [2]int{cacheFirst + 2, cacheFirst + 2 + 2*cacheWidth} {
			references[at] = partNotKnown
			vectors[at] = vector{}
		}
		if s.pps.Arithmetic {
			s.fillDifferences(list)
			if s.kind == bidirectionalSlice {
				s.fillDirects()
			}
		}
	}
	if s.adaptive {
		s.scaleNeighbors(list)
	}
}

// fillDifferences gets the differences of the vectors from the blocks around the macroblock.
//
// Parameters:
//   - list: the list of references.
func (s *slice) fillDifferences(list int) {
	cache, from := &s.cache.differences[list], s.differences[list]
	above := (*[4]difference)(cache[cacheFirst-cacheWidth:])
	*above = [4]difference{}
	if s.topType.uses(list) {
		*above = *(*[4]difference)(from[s.topAt][:])
	}
	for i, row := range s.leftRows {
		var d difference
		if s.leftType[i>>1].uses(list) {
			d = from[s.leftAt[i>>1]][6-row]
		}
		cache[cacheFirst-1+i*cacheWidth] = d
	}
	cache[cacheFirst+2], cache[cacheFirst+2+2*cacheWidth] = difference{}, difference{}
}

// fillDirects gets the types of the quarters around the macroblock.
func (s *slice) fillDirects() {
	const normal, direct = uint8(type16x16 >> 1), uint8(typeDirect >> 1)
	cache := &s.cache.directs
	fillCache(cache[cacheFirst:], 4, 4, normal)
	// look returns the type of one quarter.
	look := func(t blockType, mb, quarter int) uint8 {
		switch {
		case t.has(typeDirect):
			return direct
		case t.has(type8x8):
			return s.directs[mb][quarter]
		}
		return normal
	}
	cache[cacheFirst-cacheWidth] = look(s.topType, s.topAt, 2)
	cache[cacheFirst-cacheWidth+2] = look(s.topType, s.topAt, 3)
	cache[cacheFirst-1] = look(s.leftType[0], s.leftAt[0], int(1+s.leftRows[0]&2))
	cache[cacheFirst-1+2*cacheWidth] = look(s.leftType[1], s.leftAt[1], int(1+s.leftRows[2]&2))
}

// scaleNeighbors changes the data in the caches if the current macroblock or a neighbor is from a field, and the other one
// is from a frame.
//
// Parameters:
//   - list: the list of references.
func (s *slice) scaleNeighbors(list int) {
	references, vectors, differences := &s.cache.references[list], &s.cache.vectors[list], &s.cache.differences[list]
	scale := func(at int, t blockType) {
		if t.has(typeField) == s.field || references[at] < 0 {
			return
		}
		if s.field {
			references[at] *= 2
			vectors[at].y /= 2
			differences[at][1] >>= 1
		} else {
			references[at] >>= 1
			vectors[at].y *= 2
			differences[at][1] <<= 1
		}
	}
	const above = cacheFirst - cacheWidth
	scale(above-1, s.topLeftType)
	for i := range 4 {
		scale(above+i, s.topType)
		scale(cacheFirst-1+i*cacheWidth, s.leftType[i>>1])
	}
	scale(above+4, s.topRightType)
}

// readSkipped makes a macroblock that has no data in the stream.
func (s *slice) readSkipped() {
	s.counts[s.mb] = [48]uint8{}
	var t blockType
	if s.field {
		t = typeField
	}
	if s.kind == bidirectionalSlice {
		// The function for the direct prediction calculates the correct type.
		t |= typeLists | typeDirect | typeSkip
		if s.directSpatial {
			s.findNeighbors(t)
			s.fillCaches(t)
		}
		t = s.predictDirect(t) | typeSkip
	} else {
		t |= type16x16 | part00 | part10 | typeSkip
		s.findNeighbors(t)
		s.predictSkipped()
	}
	s.storeMotion(t)
	s.motion.types[s.mb] = t
	s.motion.qp[s.mb] = int8(s.qp)
	s.owner[s.mb] = s.number
	s.previousSkipped = true
}
