// References and vectors of the blocks for the VP9 decoder
// Copyright (C) 2013 Ronald S. Bultje <rsbultje gmail com>
// Copyright (C) 2013 Clément Bœsch <u pkh me>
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

// Ported to Go from libavcodec/vp9block.c and vp9mvs.c in FFmpeg 9.1.

package vp9

// vector is the distance between a block and its prediction in a reference, in units of 1/8 sample of luma.
type vector struct{ x, y int16 }

// motion has the vectors and the references for one unit of 8x8 samples. The references that it does not use are -1.
type motion struct {
	vectors    [2]vector
	references [2]int8
}

// usesFixed tells if a block without a second reference uses the fixed reference.
//
// Parameters:
//   - fixed: the reference.
func (n *neighbor) usesFixed(fixed int8) bool { return !n.intra && n.reference == fixed }

// compoundContext selects the probability of the flag that a block uses two references.
//
// Parameters:
//   - above, left: refer to [tile.neighbors].
func (h *header) compoundContext(above, left *neighbor) int {
	one := above
	switch {
	case above != nil && left != nil:
		if !above.compound && !left.compound {
			return number(above.usesFixed(h.fixed) != left.usesFixed(h.fixed))
		}
		if above.compound && left.compound {
			return 4
		}
		if above.compound {
			one = left
		}
		return 2 + number(one.intra || one.reference == h.fixed)
	case above == nil && left == nil:
		return 1
	case above == nil:
		one = left
	}
	if one.compound {
		return 3
	}
	return number(one.usesFixed(h.fixed))
}

// pairContext selects the probability of the variable reference in a block with two references.
//
// Parameters:
//   - above, left: refer to [tile.neighbors].
func (h *header) pairContext(above, left *neighbor) int {
	second := h.variable[1]
	one := above
	if above == nil || left == nil {
		if above == nil {
			one = left
		}
		switch {
		case one == nil || one.intra:
			return 2
		case one.compound:
			return 4 * number(one.reference != second)
		}
		return 3 * number(one.reference != second)
	}

	if above.intra || left.intra {
		if above.intra && left.intra {
			return 2
		}
		if above.intra {
			one = left
		}
		return 1 + 2*number(one.reference != second)
	}
	a, l := above.reference, left.reference
	switch {
	case a == l && a == second:
		return 0
	case above.compound && left.compound:
		return 2 + 2*number(a == l)
	case above.compound || left.compound:
		both, single := a, l
		if left.compound {
			both, single = l, a
		}
		switch {
		case both == second:
			return 1
		case single == second:
			return 2
		}
		return 4
	case a == h.fixed && l == h.variable[0] || l == h.fixed && a == h.variable[0]:
		return 4
	}
	return 1 + 2*number(a == l)
}

// uses tells if a block uses a reference. For a block with two references, this includes the fixed one.
//
// Parameters:
//   - n: the block. It must use motion.
//   - reference: the reference.
func (h *header) uses(n *neighbor, reference int8) bool {
	return n.reference == reference || n.compound && h.fixed == reference
}

// firstContext selects the probability of the flag that the single reference of a block is not the last frame.
//
// Parameters:
//   - above, left: refer to [tile.neighbors].
func (h *header) firstContext(above, left *neighbor) int {
	if above == nil || above.intra {
		above = left
	}
	if left == nil || left.intra {
		left = above
	}
	switch {
	case above == nil || above.intra:
		return 2
	case above == left:
		if above.compound {
			return 1 + number(h.uses(above, 0))
		}
		return 4 * number(above.reference == 0)
	case above.compound && left.compound:
		return 1 + number(h.uses(above, 0) || h.uses(left, 0))
	case !above.compound && !left.compound:
		return 2*number(above.reference == 0) + 2*number(left.reference == 0)
	case above.compound:
		above, left = left, above
	}
	return 3*number(above.reference == 0) + number(h.uses(left, 0))
}

// secondContext selects the probability of the flag that the single reference of a block is the alternate reference and not
// the golden one.
//
// Parameters:
//   - above, left: refer to [tile.neighbors].
func (h *header) secondContext(above, left *neighbor) int {
	const golden = 1
	if above == nil || left == nil {
		one := above
		if above == nil {
			one = left
		}
		switch {
		case one == nil || one.intra || !one.compound && one.reference == 0:
			return 2
		case one.compound:
			return 3 * number(h.uses(one, golden))
		}
		return 4 * number(one.reference == golden)
	}

	if above.intra || left.intra {
		one := above
		if above.intra {
			one = left
		}
		switch {
		case one.intra:
			return 2
		case one.compound:
			return 1 + 2*number(h.uses(one, golden))
		case one.reference == 0:
			return 3
		}
		return 4 * number(one.reference == golden)
	}
	switch {
	case above.compound && left.compound:
		if above.reference != left.reference {
			return 2
		}
		return 3 * number(h.uses(above, golden))
	case above.compound || left.compound:
		both, single := above, left
		if left.compound {
			both, single = left, above
		}
		if single.reference == 0 {
			return 1 + 2*number(h.uses(both, golden))
		}
		return 3*number(single.reference == golden) + number(h.uses(both, golden))
	case above.reference == 0 && left.reference == 0:
		return 3
	case above.reference == 0:
		return 4 * number(left.reference == golden)
	case left.reference == 0:
		return 4 * number(above.reference == golden)
	}
	return 2*number(above.reference == golden) + 2*number(left.reference == golden)
}

// decodeReferences decodes the references of the current block.
//
// Parameters:
//   - above, left: refer to [tile.neighbors].
func (t *tile) decodeReferences(above, left *neighbor) {
	b, h, c := &t.block, &t.header, t.coder
	b.compound = h.compound == compoundAlways
	if h.compound == compoundPerBlock {
		context := h.compoundContext(above, left)
		b.compound = c.bit(t.used.compound[context])
		t.counts.compound[context][number(b.compound)]++
	}
	if b.compound {
		context := h.pairContext(above, left)
		bit := c.number(t.used.pair[context])
		t.counts.pair[context][bit]++
		fixed := number(h.signs[h.fixed])
		b.references[fixed], b.references[1-fixed] = h.fixed, h.variable[bit]
		return
	}

	context := h.firstContext(above, left)
	bit := c.number(t.used.single[context][0])
	t.counts.single[context][0][bit]++
	if bit == 1 {
		context = h.secondContext(above, left)
		bit = c.number(t.used.single[context][1])
		t.counts.single[context][1][bit]++
		bit++
	}
	b.references[0] = int8(bit)
}

// motionContext selects the probabilities of the modes for the vectors.
//
// Parameters:
//   - above, left: the modes of the neighbors.
func motionContext(above, left uint8) int {
	if above < modeNearest || left < modeNearest {
		return 5 + number(above < modeNearest && left < modeNearest)
	}
	if above == modeNew || left == modeNew {
		return 3 + number(above == left)
	}
	return 2 - number(above == modeZero) - number(left == modeZero)
}

// decodeMotion decodes the filter, the modes and the vectors of the current block. It returns the index of the filter in
// filterTree.
//
// Parameters:
//   - above, left: refer to [tile.neighbors].
//   - still: all vectors are zero, because the segment does not have coefficients.
func (t *tile) decodeMotion(above, left *neighbor, still bool) (filter int) {
	b, h, c := &t.block, &t.header, t.coder
	offset := 0
	switch b.size {
	case size64x64:
		offset = 3
	case size32x32:
		offset = 1
	}
	context := motionContext(t.above[b.column+offset].mode, t.left[b.row&7+offset].mode)
	decode := func(i int) {
		b.modes[i] = uint8(c.tree(motionTree, t.used.motionModes[context][:]))
		t.counts.motionModes[context][b.modes[i]-modeNearest]++
	}
	switch {
	case b.isSmall():
	case still:
		b.modes[0] = modeZero
	default:
		decode(0)
	}

	b.filter = h.filter
	if h.filter == filterPerBlock {
		context := filterContext(above, left)
		filter = c.tree(filterTree, t.used.filters[context][:])
		t.counts.filters[context][filter]++
		b.filter = [3]int{filterRegular, filterSmooth, filterSharp}[filter]
	}

	if b.isSmall() {
		b.eachPart(func(i int) {
			decode(i)
			t.decodeVectors(i, i)
		})
		return filter
	}
	t.decodeVectors(0, wholeBlock)
	for i := 1; i < 4; i++ {
		b.modes[i], b.vectors[i] = b.modes[0], b.vectors[0]
	}
	return filter
}

// filterContext selects the probabilities of the filter.
//
// Parameters:
//   - above, left: refer to [tile.neighbors].
func filterContext(above, left *neighbor) int {
	hasAbove, hasLeft := above != nil && above.mode >= modeNearest, left != nil && left.mode >= modeNearest
	switch {
	case hasAbove && (!hasLeft || above.filter == left.filter):
		return int(above.filter)
	case hasLeft && !hasAbove:
		return int(left.filter)
	}
	return 3
}

// keepVectors keeps the vectors at the end of the current block for the next blocks.
func (t *tile) keepVectors() {
	b := &t.block
	above, left := t.aboveVectors[2*b.column:][:2*b.width], t.leftVectors[2*(b.row&7):][:2*b.height]
	for i := range above {
		above[i] = b.vectors[3]
	}
	for i := range left {
		left[i] = b.vectors[3]
	}
	if b.isSmall() {
		above[0], left[0] = b.vectors[2], b.vectors[1]
	}
}

// wholeBlock is the number of the part for vectors that are for the full block.
const wholeBlock = -1

// neighborOffsets has the positions of the units that can have the vector of the current block, for each size. The first
// value of a position is the column.
var neighborOffsets = [13][8][2]int8{
	{{3, -1}, {-1, 3}, {4, -1}, {-1, 4}, {-1, -1}, {0, -1}, {-1, 0}, {6, -1}},
	{{0, -1}, {-1, 0}, {4, -1}, {-1, 2}, {-1, -1}, {0, -3}, {-3, 0}, {2, -1}},
	{{-1, 0}, {0, -1}, {-1, 4}, {2, -1}, {-1, -1}, {-3, 0}, {0, -3}, {-1, 2}},
	{{1, -1}, {-1, 1}, {2, -1}, {-1, 2}, {-1, -1}, {0, -3}, {-3, 0}, {-3, -3}},
	{{0, -1}, {-1, 0}, {2, -1}, {-1, -1}, {-1, 1}, {0, -3}, {-3, 0}, {-3, -3}},
	{{-1, 0}, {0, -1}, {-1, 2}, {-1, -1}, {1, -1}, {-3, 0}, {0, -3}, {-3, -3}},
	{{0, -1}, {-1, 0}, {1, -1}, {-1, 1}, {-1, -1}, {0, -3}, {-3, 0}, {-3, -3}},
	{{0, -1}, {-1, 0}, {1, -1}, {-1, -1}, {0, -2}, {-2, 0}, {-2, -1}, {-1, -2}},
	{{-1, 0}, {0, -1}, {-1, 1}, {-1, -1}, {-2, 0}, {0, -2}, {-1, -2}, {-2, -1}},
	{{0, -1}, {-1, 0}, {-1, -1}, {0, -2}, {-2, 0}, {-1, -2}, {-2, -1}, {-2, -2}},
	{{0, -1}, {-1, 0}, {-1, -1}, {0, -2}, {-2, 0}, {-1, -2}, {-2, -1}, {-2, -2}},
	{{0, -1}, {-1, 0}, {-1, -1}, {0, -2}, {-2, 0}, {-1, -2}, {-2, -1}, {-2, -2}},
	{{0, -1}, {-1, 0}, {-1, -1}, {0, -2}, {-2, 0}, {-1, -2}, {-2, -1}, {-2, -2}},
}

// limit moves a vector into the permitted range of the current block.
//
// Parameters:
//   - v: the vector.
func (b *block) limit(v vector) vector {
	return vector{
		min(max(v.x, b.smallestVector.x), b.largestVector.x), min(max(v.y, b.smallestVector.y), b.largestVector.y),
	}
}

// search finds the first vector in a list, or the first one that is different from it.
type search struct {
	block    *block
	second   bool // Find the second vector.
	part     int
	first    vector
	hasFirst bool
	other    vector // The last vector whose limited value is equal to the first one. This is only for the parts 1 to 3.
	hasOther bool
	result   vector
}

// addOwn examines a vector from a different part of the same block. It returns true if this is the result.
//
// Parameters:
//   - v: the vector.
func (s *search) addOwn(v vector) bool {
	if !s.second || s.hasFirst && v != s.first {
		s.result = v
		return true
	}
	s.first, s.hasFirst = v, true
	return false
}

// add examines the vector of a neighbor. It returns true if this is the result.
//
// Parameters:
//   - v: the vector.
func (s *search) add(v vector) bool {
	if s.part <= 0 {
		if !s.second || s.hasFirst && v != s.first {
			s.result = s.block.limit(v)
			return true
		}
		s.first, s.hasFirst = v, true
		return false
	}

	if s.hasOther && v == s.other {
		return false
	}
	limited := s.block.limit(v)
	switch {
	case limited != s.first:
		s.result = limited
		return true
	case s.hasOther:
		return true // The reference decoder has this error. The result is zero.
	}
	s.other, s.hasOther = v, true
	return false
}

// addSame examines the vectors that a unit has for a reference. It returns true if one is the result.
//
// Parameters:
//   - m: the unit.
//   - reference: the reference.
func (s *search) addSame(m *motion, reference int8) bool {
	switch reference {
	case m.references[0]:
		return s.add(m.vectors[0])
	case m.references[1]:
		return s.add(m.vectors[1])
	}
	return false
}

// addDifferent examines the vectors that a unit has for other references. It returns true if one is the result.
//
// Parameters:
//   - m: the unit.
//   - reference: the reference.
//   - signs: refer to [header]. Vectors with an opposite direction change their signs.
func (s *search) addDifferent(m *motion, reference int8, signs *[3]bool) bool {
	for i, other := range m.references {
		// The reference decoder compares the vectors before it changes their signs.
		if other < 0 || other == reference || i == 1 && m.vectors[0] == m.vectors[1] {
			continue
		}
		v := m.vectors[i]
		if signs[other] != signs[reference] {
			v = vector{-v.x, -v.y}
		}
		if s.add(v) {
			return true
		}
	}
	return false
}

// predictVector finds a vector for the current block in its neighbors and in the last frame.
//
// Parameters:
//   - list: 0 for the first reference and 1 for the second one.
//   - part: the number of the part of the block, or wholeBlock.
//   - second: find the second vector, not the first one.
func (t *tile) predictVector(list, part int, second bool) vector {
	b := &t.block
	reference := b.references[list]
	s := search{block: b, second: second, part: part}
	for i := part; i > 0; i-- {
		// The parts 1 and 2 use only the part 0.
		if source := i - 1; (part == 3 || source == 0) && s.addOwn(b.vectors[source][list]) {
			return s.result
		}
	}

	units, stride := t.motion, t.stride
	at := b.row*stride + b.column
	offsets := &neighborOffsets[b.size]
	first := 0
	if part >= 0 {
		if b.row > 0 {
			m := motion{t.aboveVectors[2*b.column+part&1], units[at-stride].references}
			if s.addSame(&m, reference) {
				return s.result
			}
		}
		if b.column > t.start {
			m := motion{t.leftVectors[2*(b.row&7)+part>>1], units[at-1].references}
			if s.addSame(&m, reference) {
				return s.result
			}
		}
		first = 2
	}
	var near [8]*motion
	for i, offset := range offsets {
		column, row := b.column+int(offset[0]), b.row+int(offset[1])
		if column < t.start || column >= t.columns || row < 0 || row >= t.rows {
			continue
		}
		near[i] = &units[row*stride+column]
		if i >= first && s.addSame(near[i], reference) {
			return s.result
		}
	}
	var last *motion
	if t.lastMotion != nil {
		if last = &t.lastMotion[at]; s.addSame(last, reference) {
			return s.result
		}
	}
	for _, m := range near {
		if m != nil && s.addDifferent(m, reference, &t.header.signs) {
			return s.result
		}
	}
	if last != nil && s.addDifferent(last, reference, &t.header.signs) {
		return s.result
	}
	return b.limit(vector{})
}

// decodeVectors finds the vectors of the current block or of one of its parts.
//
// Parameters:
//   - i: the index for the mode and the vectors.
//   - part: the number of the part, or wholeBlock.
func (t *tile) decodeVectors(i, part int) {
	b := &t.block
	mode := b.modes[i]
	b.vectors[i] = [2]vector{}
	if mode == modeZero {
		return
	}
	if mode == modeNew {
		part = wholeBlock
	}
	for list := range 1 + number(b.compound) {
		v := t.predictVector(list, part, mode == modeNear)
		if part == wholeBlock {
			eighths := t.header.eighths && max(v.x, -v.x, v.y, -v.y) < 64
			if !eighths {
				v = vector{toEven(v.x), toEven(v.y)}
			}
			if mode == modeNew {
				v = t.decodeDifference(v, eighths)
			}
		}
		b.vectors[i][list] = v
	}
}

// toEven changes an odd component to the next even number in the direction of zero.
//
// Parameters:
//   - v: the component.
func toEven(v int16) int16 { return v / 2 * 2 }

// decodeDifference decodes the difference between a vector and its prediction.
//
// Parameters:
//   - v: the prediction.
//   - eighths: the difference can have units of 1/8 sample.
func (t *tile) decodeDifference(v vector, eighths bool) vector {
	joint := t.coder.tree(jointTree, t.used.joint[:])
	t.counts.joint[joint]++
	if joint >= 2 {
		v.y += t.decodeComponent(0, eighths)
	}
	if joint&1 != 0 {
		v.x += t.decodeComponent(1, eighths)
	}
	return v
}

// decodeComponent decodes one component of a difference.
//
// Parameters:
//   - index: 0 for the vertical component and 1 for the horizontal one.
//   - eighths: the difference can have units of 1/8 sample.
func (t *tile) decodeComponent(index int, eighths bool) int16 {
	c, p, n := t.coder, &t.used.components[index], &t.counts.components[index]
	sign := c.number(p.sign)
	n.sign[sign]++
	class := c.tree(classTree, p.classes[:])
	n.classes[class]++

	size, base := 0, 0
	fractions, eighth := p.fractions[:], p.eighth
	fractionCounts, eighthCounts := &n.fractions, &n.eighth
	if class == 0 {
		size = c.number(p.small)
		n.small[size]++
		fractions, eighth = p.smallFractions[size][:], p.smallEighth
		fractionCounts, eighthCounts = &n.smallFractions[size], &n.smallEighth
	} else {
		for i := range class {
			bit := c.number(p.bits[i])
			n.bits[i][bit]++
			size |= bit << uint(i)
		}
		base = 8 << uint(class)
	}
	fraction := c.tree(fractionTree, fractions)
	fractionCounts[fraction]++
	last := 1
	if eighths {
		last = c.number(eighth)
	}
	eighthCounts[last]++ // The reference decoder also counts a value that is not in the stream.
	value := int16(base + size<<3 + fraction<<1 + last + 1)
	if sign != 0 {
		return -value
	}
	return value
}
