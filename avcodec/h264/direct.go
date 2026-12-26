// Direct prediction of motion vectors in H.264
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

// Ported to Go from libavcodec/h264_direct.c in FFmpeg 9.1.

package h264

// A direct prediction calculates the vectors of a block without data in the stream. The spatial prediction uses the
// neighbors. The temporal prediction uses the vectors at the same position in the first picture of the second list, the
// colocated picture.

// directState has the data for the direct prediction in one slice.
type directState struct {
	// parity is the field of the colocated picture that a macroblock from a frame uses.
	parity int
	// fieldOffset is the distance to the row of the colocated macroblock, if the fields have different parities.
	fieldOffset int
	// references changes a reference of the colocated picture to a reference of the slice. The first index is the list of the
	// colocated picture. The entries from 16 are for macroblocks from fields.
	references      [2][48]int
	fieldReferences [2][2][48]int // The same for macroblocks from fields. The first index is the parity.
	scales          [32]int       // The scale of a vector for each reference in the first list.
	fieldScales     [2][32]int
}

// referenceKey identifies a reference in the data of a picture.
//
// Parameters:
//   - r: the reference.
func referenceKey(r *reference) int { return 4*r.picture.frameNumber + int(r.structure&fullFrame) }

// distance8 returns the difference between two positions, with a limit to eight bits.
//
// Parameters:
//   - a, b: the positions in the output order.
func distance8(a, b int32) int { return int(min(max(int64(a)-int64(b), -128), 127)) }

// vectorScale returns the scale for the vectors of a direct prediction, or for implicit weights. 256 is a scale of one.
//
// Parameters:
//   - r: the reference in the first list.
//   - current: the position of the current picture in the output order.
//   - other: the position of the reference in the second list.
func vectorScale(r *reference, current, other int32) int {
	size := distance8(other, r.order)
	if size == 0 || r.picture.long {
		return 256
	}
	factor := (16384 + max(size, -size)>>1) / size
	return min(max((distance8(current, r.order)*factor+32)>>6, -1024), 1023)
}

// startDirect prepares the direct prediction for a slice. It also stores the references of the slice in the picture for
// subsequent pictures.
func (s *slice) startDirect() {
	p, d := s.picture, &s.direct
	parity := 0
	if s.structure == bottomField {
		parity = 1
	}
	for list := range s.listCount {
		keys := &p.referenceKeys[parity][list]
		*keys = (*keys)[:0]
		for i := range s.referenceCounts[list] {
			*keys = append(*keys, referenceKey(&s.references[list][i]))
		}
	}
	if s.structure == fullFrame {
		for list := range s.listCount {
			p.referenceKeys[1][list] = append(p.referenceKeys[1][list][:0], p.referenceKeys[0][list]...)
		}
	}
	d.fieldOffset = 0
	if s.listCount != 2 || s.referenceCounts[1] == 0 {
		return
	}

	colocated := &s.references[1][0]
	other := parity
	switch {
	case s.structure == fullFrame:
		orders := colocated.picture.fieldOrders
		d.parity = 0
		if absolute(int64(orders[0])-int64(p.order)) >= absolute(int64(orders[1])-int64(p.order)) {
			d.parity = 1
		}
		parity, other = d.parity, d.parity
	default:
		other = boolInt(colocated.structure&topField == 0)
		if s.structure&colocated.structure == 0 && !colocated.picture.adaptive {
			d.fieldOffset = 2*int(colocated.structure) - 3
		}
	}
	if s.directSpatial {
		return
	}

	for list := range 2 {
		s.mapReferences(&d.references[list], list, parity, other, false)
		if s.adaptive {
			for field := range 2 {
				s.mapReferences(&d.fieldReferences[field][list], list, field, field, true)
			}
		}
	}
	current := p.order
	if s.structure != fullFrame {
		current = p.fieldOrders[boolInt(s.structure == bottomField)]
	}
	for i := range s.referenceCounts[0] {
		d.scales[i] = vectorScale(&s.references[0][i], current, colocated.order)
	}
	if s.adaptive {
		for field := range 2 {
			for i := range 2 * s.referenceCounts[0] {
				d.fieldScales[field][i^field] =
					vectorScale(&s.references[0][16+i], p.fieldOrders[field], colocated.picture.fieldOrders[field])
			}
		}
	}
}

// absolute returns the size of a number.
//
// Parameters:
//   - v: the number.
func absolute(v int64) int64 { return max(v, -v) }

// mapReferences finds the references of the colocated picture in the first list of the slice.
//
// Parameters:
//   - to: the function writes the number of each reference here.
//   - list: the list of the colocated picture.
//   - field: the parity of the current field.
//   - other: the parity of the colocated field.
//   - fields: the function uses the references to fields in a frame with macroblocks from fields.
func (s *slice) mapReferences(to *[48]int, list, field, other int, fields bool) {
	*to = [48]int{} // A missing reference uses the first picture.
	picture := s.references[1][0].picture
	first, last := 0, s.referenceCounts[0]
	if fields {
		first, last = 16, 16+2*s.referenceCounts[0]
	}
	separate := fields || s.structure != fullFrame
	for parity := range 2 {
		for old, key := range picture.referenceKeys[other][list] {
			if !separate {
				key |= 3
			} else if key&3 == 3 {
				key = key&^3 + parity + 1
			}
			for i := first; i < last; i++ {
				if referenceKey(&s.references[0][i]) != key {
					continue
				}
				current := i
				if fields {
					current = (i - 16) ^ field
				}
				if at := 2*old + parity ^ field + 16; picture.adaptive && at < len(to) {
					to[at] = current
				}
				if parity == field || !separate {
					to[old] = current
				}
				break
			}
		}
	}
}

// colocated has the position of the colocated vectors for the upper and the lower quarters of a macroblock.
type colocated struct {
	types  [2]blockType
	mb     [2]int
	rows   [2]int // The rows of the vectors for a transform of 8x8 samples.
	halves [2]int // The number of the first quarter.
	differ bool   // Only one of the two macroblocks is from a field.
}

// isWhole tells if a colocated macroblock has only one vector or no vector.
const isWhole = type16x16 | typeIntra

// findColocated finds the colocated macroblock. It returns the type of the current macroblock and the type of the
// quarters with direct prediction.
//
// Parameters:
//   - t: the type of the current macroblock.
func (s *slice) findColocated(t blockType) (colocated, blockType, blockType) {
	picture := s.references[1][0].picture
	types := picture.motion.types
	quarters := t.has(type8x8)
	quarter := type16x16 | typeDirect
	c := colocated{mb: [2]int{s.mb, s.mb}, rows: [2]int{0, 3}, halves: [2]int{0, 2}}

	isField := picture.fieldPicture || types[s.mb].has(typeField)
	if t.has(typeField) && !isField {
		// Each half of the macroblock uses one macroblock of the pair.
		top := s.mb - s.y&1*s.stride
		c.mb = [2]int{top, top + s.stride}
		c.rows = [2]int{0, 2}
		c.differ = true
		c.types = [2]blockType{types[top] &^ typeField, types[top+s.stride] &^ typeField}
		if c.types[0].has(isWhole) && c.types[1].has(isWhole) && !quarters {
			return c, t | type16x8 | typeDirect, quarter
		}
		return c, t | type8x8, quarter
	}

	if isField {
		if t.has(typeField) {
			mb := s.mb + s.stride*s.direct.fieldOffset
			c.mb = [2]int{mb, mb}
		} else {
			// The macroblock uses one half of a macroblock in a field.
			mb := s.mb + (s.direct.parity-s.y&1)*s.stride
			half := s.y & 1 * 2
			c.mb = [2]int{mb, mb}
			c.rows = [2]int{half, half + 1}
			c.halves = [2]int{half, half}
			c.differ = true
		}
	}
	other := types[c.mb[0]]
	c.types = [2]blockType{other, other}
	if isField {
		c.types = [2]blockType{other | typeField, other | typeField}
	}
	switch {
	case !quarters && other.has(isWhole):
		return c, t | type16x16 | typeDirect, quarter
	case !quarters && other.has(type16x8|type8x16):
		return c, t | typeDirect | other&(type16x8|type8x16), quarter
	case !s.sps.Direct8x8:
		quarter = type8x8 | typeDirect
	}
	return c, t | type8x8, quarter
}

// isStill tells if a vector is almost zero.
func (v vector) isStill() bool { return uint16(v.x+1) <= 2 && uint16(v.y+1) <= 2 }

// asWhole changes the type of a macroblock whose quarters have the same vector.
//
// Parameters:
//   - t: the type.
func asWhole(t blockType) blockType {
	return t&^(type8x8|type16x8|type8x16|typePart1List0|typePart1List1) | type16x16 | typeDirect
}

// predictDirect calculates the vectors and the references of a macroblock, or of its quarters with a direct type. It
// returns the type of the macroblock.
//
// Parameters:
//   - t: the type.
func (s *slice) predictDirect(t blockType) blockType {
	if s.directSpatial {
		return s.predictSpatial(t)
	}
	return s.predictTemporal(t)
}

// fillMotion writes the vectors and the references of one part to the caches.
//
// Parameters:
//   - at: the position of the part.
//   - size: the size of the part in blocks.
//   - references: the references for the two lists.
//   - vectors: the vectors for the two lists.
func (s *slice) fillMotion(at, size int, references [2]int8, vectors [2]vector) {
	for list := range 2 {
		fillCache(s.cache.references[list][at:], size, size, references[list])
		fillCache(s.cache.vectors[list][at:], size, size, vectors[list])
	}
}

// predictNear calculates the references and the vectors from the neighbors.
func (s *slice) predictNear() (references [2]int8, vectors [2]vector) {
	const left, top, corner = cacheFirst - 1, cacheFirst - cacheWidth, cacheFirst - cacheWidth + 4
	for list := range 2 {
		cache, from := &s.cache.references[list], &s.cache.vectors[list]
		third := corner
		if cache[corner] == partNotKnown {
			third = top - 1
		}
		// The smallest number is the result. Negative numbers are larger than all others.
		reference := int8(min(uint8(cache[left]), uint8(cache[top]), uint8(cache[third])))
		if reference < 0 {
			references[list] = listNotUsed
			continue
		}
		references[list] = reference
		vectors[list] = chooseVector(from[left], from[top], from[third],
			int(cache[left]), int(cache[top]), int(cache[third]), int(reference))
	}
	return references, vectors
}

// predictSpatial calculates the vectors from the neighbors. A vector is zero if the colocated block does not move.
//
// Parameters:
//   - t: the type.
func (s *slice) predictSpatial(t blockType) blockType {
	references, vectors := s.predictNear()
	quarters := t.has(type8x8)
	lists := typeLists
	for list, reference := range references {
		if reference < 0 {
			lists &^= typeList0 << (2 * list)
		}
	}
	if lists == 0 {
		references, lists = [2]int8{}, typeLists
	}
	if !quarters {
		t = t&^typeLists | lists
	}
	if !quarters && vectors == [2]vector{} {
		s.fillMotion(cacheFirst, 4, references, vectors)
		return asWhole(t)
	}

	c, t, quarter := s.findColocated(t)
	quarter |= lists
	picture := s.references[1][0].picture
	motion := picture.motion
	// Old versions of x264 did not examine the second list.
	bothLists := c.differ || s.x264Build < 0 || s.x264Build > 33
	// colocatedList returns the list whose vectors show if the block moves, or -1.
	colocatedList := func(half, at int) int {
		mb := c.mb[half]
		switch {
		case c.types[half].has(typeIntra) || picture.long:
			return -1
		case motion.references[0][mb][at] == 0:
			return 0
		case motion.references[0][mb][at] < 0 && motion.references[1][mb][at] == 0 && bothLists:
			return 1
		}
		return -1
	}
	// The vectors of a block that does not move are zero only for the first reference.
	still := vectors
	for list, reference := range references {
		if reference == 0 {
			still[list] = vector{}
		}
	}

	if t.has(type16x16) {
		if list := colocatedList(0, 0); list >= 0 && motion.vectors[list][c.mb[0]][0].isStill() {
			vectors = still
		}
		s.fillMotion(cacheFirst, 4, references, vectors)
		return t
	}
	count := 0
	for i := range 4 {
		if quarters && !s.quarters[i].has(typeDirect) {
			continue
		}
		s.quarters[i] = quarter
		at := int(cacheIndex[4*i])
		s.fillMotion(at, 2, references, vectors)
		x, half := i&1, i>>1
		list := colocatedList(half, c.halves[half]+x)
		if list < 0 {
			continue
		}
		from := &motion.vectors[list][c.mb[half]]
		if quarter.has(type16x16) {
			if from[c.rows[half]*4+x*3].isStill() {
				s.fillMotion(at, 2, references, still)
				count += 4
			}
			continue
		}
		small := 0
		for j := range 4 {
			if from[(half*2+j>>1)*4+x*2+j&1].isStill() {
				s.fillMotion(int(cacheIndex[4*i+j]), 1, references, still)
				small++
			}
		}
		if small&3 == 0 {
			s.quarters[i] = quarter&^type8x8 | type16x16
		}
		count += small
	}
	if !quarters && count&15 == 0 {
		t = asWhole(t)
	}
	return t
}

// predictTemporal calculates the vectors from the colocated vectors. The scale depends on the distance between the
// pictures.
//
// Parameters:
//   - t: the type.
func (s *slice) predictTemporal(t blockType) blockType {
	quarters := t.has(type8x8)
	c, t, quarter := s.findColocated(t)
	quarter |= typePart0List0 | typePart0List1
	picture := s.references[1][0].picture
	motion, d := picture.motion, &s.direct

	field := t.has(typeField)
	maps, scales := &d.references, &d.scales
	if s.adaptive && field {
		maps, scales = &d.fieldReferences[s.y&1], &d.fieldScales[s.y&1]
	}
	offset := 0
	if picture.adaptive && c.types[0].has(typeField) {
		offset = 16
	}
	// find returns the reference in the first list, and the colocated list.
	find := func(half, at int) (reference, list int) {
		mb := c.mb[half]
		old := int(motion.references[0][mb][at])
		if old < 0 {
			list, old = 1, max(int(motion.references[1][mb][at]), 0)
		}
		return maps[list][(old+offset)%48], list
	}
	// scale calculates the two vectors from the colocated vector.
	scale := func(reference int, from vector) [2]vector {
		x, y, factor := int(from.x), int(from.y), scales[reference&31]
		if c.differ {
			if field {
				y /= 2
			} else {
				y *= 2
			}
		}
		toX, toY := (factor*x+128)>>8, (factor*y+128)>>8
		return [2]vector{{int16(toX), int16(toY)}, {int16(toX - x), int16(toY - y)}}
	}

	if t.has(type16x16) {
		var reference, list int
		var vectors [2]vector
		if !c.types[0].has(typeIntra) {
			reference, list = find(0, 0)
			vectors = scale(reference, motion.vectors[list][c.mb[0]][0])
		}
		s.fillMotion(cacheFirst, 4, [2]int8{int8(reference), 0}, vectors)
		return t
	}
	for i := range 4 {
		if quarters && !s.quarters[i].has(typeDirect) {
			continue
		}
		s.quarters[i] = quarter
		at := int(cacheIndex[4*i])
		x, half := i&1, i>>1
		if c.types[half].has(typeIntra) {
			s.fillMotion(at, 2, [2]int8{}, [2]vector{})
			continue
		}
		reference, list := find(half, c.halves[half]+x)
		references := [2]int8{int8(reference), 0}
		from := &motion.vectors[list][c.mb[half]]
		if quarter.has(type16x16) {
			s.fillMotion(at, 2, references, scale(reference, from[c.rows[half]*4+x*3]))
			continue
		}
		for j := range 4 {
			s.fillMotion(int(cacheIndex[4*i+j]), 1, references, scale(reference, from[(half*2+j>>1)*4+x*2+j&1]))
		}
	}
	return t
}
