// dav1d, syntax of the blocks with motion
// Copyright © 2018-2021, VideoLAN and dav1d authors
// Copyright © 2018, Two Orioles, LLC
// The file COPYING has the licence.

// Ported to Go from src/decode.c in dav1d 1.6.0.

package dav1d

import "math/bits"

// readVectorPart reads the difference of one component of a vector.
//
// Parameters:
//   - m: the probabilities.
//   - precision: -1 for full samples, 0 for a precision of one quarter, and 1 for one eighth.
func (r *symbolReader) readVectorPart(m *vectorModel, precision int) int16 {
	isNegative := r.adaptiveBit(&m.sign)
	class := r.symbol(m.classes[:], 10)
	var whole int
	fraction, eighth := 3, 1
	fractions, lowBit := &m.fractions, &m.eighth
	if class == 0 {
		whole = number(r.adaptiveBit(&m.smallBit))
		fractions, lowBit = &m.smallFractions[whole], &m.smallEighth
	} else {
		whole = 1 << uint(class)
		for i := range class {
			whole |= number(r.adaptiveBit(&m.bits[i])) << uint(i)
		}
	}
	if precision >= 0 {
		fraction = r.symbol(fractions[:], 3)
		if precision > 0 {
			eighth = number(r.adaptiveBit(lowBit))
		}
	}
	v := int16(whole<<3 | fraction<<1 | eighth + 1)
	if isNegative {
		return -v
	}
	return v
}

// addDifference reads the difference between a vector and its prediction.
//
// Parameters:
//   - v: the prediction.
//   - precision: refer to readVectorPart.
func (t *tileReader) addDifference(v vector, precision int) vector {
	joint := t.symbols.symbol(t.model.inter.joints[:], 3)
	if joint&jointVertical != 0 {
		v.y += t.symbols.readVectorPart(&t.model.vectors[0], precision)
	}
	if joint&jointHorizontal != 0 {
		v.x += t.symbols.readVectorPart(&t.model.vectors[1], precision)
	}
	return v
}

// precision returns the precision of the vectors in the bitstream. Refer to readVectorPart.
func (t *tileReader) precision() int {
	return number(t.header.eighths) - number(t.header.integerVectors)
}

// readCopy reads the elements of a block that is a copy of an earlier part of the same frame. The result is false if the position of
// the part is not possible.
//
// Parameters:
//   - state: receives the state for later blocks.
func (t *tileReader) readCopy(state *unitState) bool {
	b := t.block
	c, tile := &t.search, &t.vectors
	tile.find(c, references2{0, -1}, b.size, b.edges&topRight444 != 0, t.x, t.y)
	large := t.square / 32
	v := c.list[0].vectors[0]
	if v == (vector{}) {
		v = c.list[1].vectors[0]
	}
	switch {
	case v != (vector{}):
	case t.y-(16<<uint(large)) < tile.rows.start:
		v.x = int16(-512<<uint(large) - 2048)
	default:
		v.y = int16(-512 << uint(large))
	}
	v = t.addDifference(v, -1)

	// Move the part to the area of the tile that is decoded.
	leftEdge, topEdge := 4*tile.columns.start, 4*tile.rows.start
	if b.hasChroma {
		if t.width < 2 {
			leftEdge += 4 * t.smallX
		}
		if t.height < 2 {
			topEdge += 4 * t.smallY
		}
	}
	rightEdge := (tile.columns.end + t.width - 1) &^ (t.width - 1) * 4
	x := span{start: 4*t.x + int(v.x>>3)}
	y := span{start: 4*t.y + int(v.y>>3)}
	x.end, y.end = x.start+4*t.width, y.start+4*t.height
	if x.start < leftEdge {
		x.move(leftEdge - x.start)
	} else if x.end > rightEdge {
		x.move(rightEdge - x.end)
	}
	if y.start < topEdge {
		y.move(topEdge - y.start)
	}
	size := 4 * t.square
	squareX, squareY := t.x*4&^(size-1), t.y*4&^(size-1)
	if y.end > squareY && x.end > squareX {
		// The part overlaps the current superblock.
		if y.start-topEdge >= y.end-squareY {
			y.move(squareY - y.end)
		} else if x.start-leftEdge >= x.end-squareX {
			x.move(squareX - x.end)
		}
	}
	if y.end > squareY+size {
		y.move(squareY + size - y.end)
	}
	if y.end > squareY && x.end > squareX {
		return false
	}
	b.vectors[0] = vector{int16((y.start - 4*t.y) * 8), int16((x.start - 4*t.x) * 8)}
	b.filter = filterLinear
	b.references = [2]int8{-1, -1}
	state.mode = modeMean

	t.readTransforms()
	t.readResidues()
	n := neighbor{references: references2{0, -1}, vectors: [2]vector{b.vectors[0]}, size: b.size}
	tile.fill(n, t.x, t.y, t.width, t.height)
	return true
}

// move changes the position of a range.
//
// Parameters:
//   - distance: the distance.
func (s *span) move(distance int) { s.start, s.end = s.start+distance, s.end+distance }

// readReference reads the number of the reference for a block with one reference.
//
// Parameters:
//   - near: the adjacent blocks.
func (t *tileReader) readReference(near surroundings) int8 {
	r, lists := &t.symbols, &t.model.inter.references
	c := near.count()
	// read reads one of the elements.
	read := func(i, context int) bool { return r.adaptiveBit(&lists[i][context]) }
	switch {
	case read(0, c.group()):
		if read(1, c.later()) {
			return 6
		}
		return int8(4 + number(read(5, c.later1())))
	case read(2, c.earlier()):
		return int8(2 + number(read(4, c.earlier2())))
	}
	return int8(number(read(3, c.earlier1())))
}

// readReferences reads the numbers of the references for a block with two references.
//
// Parameters:
//   - near: the adjacent blocks.
func (t *tileReader) readReferences(near surroundings) (list [2]int8) {
	r, m := &t.symbols, &t.model.inter
	c := near.count()
	if r.adaptiveBit(&m.isTwoWay[near.direction()]) {
		if r.adaptiveBit(&m.forward[0][c.earlier()]) {
			list[0] = int8(2 + number(r.adaptiveBit(&m.forward[2][c.earlier2()])))
		} else {
			list[0] = int8(number(r.adaptiveBit(&m.forward[1][c.earlier1()])))
		}
		if r.adaptiveBit(&m.backward[0][c.later()]) {
			list[1] = 6
		} else {
			list[1] = int8(4 + number(r.adaptiveBit(&m.backward[1][c.later1()])))
		}
		return list
	}
	if r.adaptiveBit(&m.oneWay[0][c.group()]) {
		return [2]int8{4, 6}
	}
	if !r.adaptiveBit(&m.oneWay[1][c.second()]) {
		return [2]int8{0, 1}
	}
	return [2]int8{0, int8(2 + number(r.adaptiveBit(&m.oneWay[2][c.earlier2()])))}
}

// readChoice reads the index of the vector in the list of predictions.
//
// Parameters:
//   - first: the smallest index. A bit tells if the index is larger. There is a maximum of two bits.
func (t *tileReader) readChoice(first int) int {
	c := &t.search
	i := first
	for ; i < first+2 && c.count > i+1; i++ {
		if !t.symbols.adaptiveBit(&t.model.inter.isLater[c.choiceContext(i)]) {
			break
		}
	}
	return i
}

// readInter reads the elements of a block with motion.
//
// Parameters:
//   - state: receives the state for later blocks.
//   - near: the adjacent blocks.
//   - s: the features of the segment.
func (t *tileReader) readInter(state *unitState, near surroundings, s *segment) {
	b, m, r := t.block, &t.model.inter, &t.symbols
	isSmall := min(t.width, t.height) == 1
	hasFeature := s.skip || s.global
	usesFilter := false // The bitstream selects the interpolation filter.
	switch {
	case state.skipMode != 0:
		b.references = [2]int8{int8(t.header.skipReferences[0]), int8(t.header.skipReferences[1])}
		b.mix, b.interMode = mixAverage, pairNearestNearest
		t.findVectors()
		for i := range b.vectors {
			b.vectors[i] = t.search.list[0].vectors[i].rounded(t.header)
		}
	case s.reference == -1 && !hasFeature && t.header.pairs && !isSmall && r.adaptiveBit(&m.isPair[near.pair()]):
		usesFilter = t.readPair(near)
	default:
		usesFilter = t.readSingle(near, s)
	}

	filters := [2]uint8{t.header.filter, t.header.filter}
	if t.header.filter == tapsSwitchable {
		filters = [2]uint8{}
		if usesFilter {
			isPair := b.mix != mixNone
			filters[0] = uint8(r.symbol(m.filters[0][near.filter(isPair, 0, b.references[0])][:], 2))
			filters[1] = filters[0]
			if t.sequence.twoFilters {
				filters[1] = uint8(r.symbol(m.filters[1][near.filter(isPair, 1, b.references[0])][:], 2))
			}
		}
	}
	b.filter = filterPairOf[filters[1]][filters[0]]
	t.readTransforms()
	if b.mix == mixNone {
		t.findAdjacent(near)
		t.cornerFilter = b.filter
	}
	t.readResidues()
	if t.hasMasks {
		t.markInter()
	}

	n := neighbor{size: b.size, vectors: b.vectors, references: references2{b.references[0] + 1, b.references[1] + 1}}
	if b.mix != mixNone {
		n.isGlobal = b.interMode == pairGlobalGlobal
		n.isNew = pairParts[b.interMode][0] == vectorNew || pairParts[b.interMode][1] == vectorNew
	} else {
		n.references[1] = -1
		if b.interIntra != interIntraNone {
			n.references[1] = 0
		}
		n.isGlobal = b.interMode == vectorGlobal && !isSmall
		n.isNew = b.interMode == vectorNew
	}
	t.vectors.fill(n, t.x, t.y, t.width, t.height)
	state.mode, state.mix, state.references, state.filters = b.interMode, b.mix, b.references, filters
}

// findVectors finds the predictions of the vectors for the references of the block. It returns the context for the mode.
func (t *tileReader) findVectors() int {
	b := t.block
	references := references2{b.references[0] + 1, -1}
	if b.references[1] >= 0 {
		references[1] = b.references[1] + 1
	}
	return t.vectors.find(&t.search, references, b.size, b.edges&topRight444 != 0, t.x, t.y)
}

// globalVector returns the vector of the motion of the full frame.
//
// Parameters:
//   - reference: the reference.
func (t *tileReader) globalVector(reference int8) vector {
	return t.header.global[reference].vectorAt(t.x, t.y, t.width, t.height, t.header)
}

// readPair reads the elements of a block with two references. The result is true if the bitstream selects the interpolation filter.
//
// Parameters:
//   - near: the adjacent blocks.
func (t *tileReader) readPair(near surroundings) (usesFilter bool) {
	b, m, r := t.block, &t.model.inter, &t.symbols
	b.references = t.readReferences(near)
	context := t.findVectors()
	b.interMode = uint8(r.symbol(m.pairModes[context][:], pairModes-1))
	parts := &pairParts[b.interMode]
	choice := 0
	if b.interMode == pairNewNew {
		choice = t.readChoice(0)
	} else if parts[0] == vectorNear || parts[1] == vectorNear {
		choice = t.readChoice(1)
	}
	usesFilter = min(t.width, t.height) == 1 || b.interMode != pairGlobalGlobal
	for i, part := range parts {
		v := t.search.list[choice].vectors[i]
		switch part {
		case vectorGlobal:
			usesFilter = usesFilter || t.header.global[b.references[i]].kind == warpTranslation
			v = t.globalVector(b.references[i])
		case vectorNew:
			v = t.addDifference(v, t.precision())
		default:
			v = v.rounded(t.header)
		}
		b.vectors[i] = v
	}

	if t.sequence.masks && r.adaptiveBit(&m.isMasked[near.mask()]) {
		b.mix = mixSegments
		if isOneOf(b.size, wedgeSizes) {
			context := wedgeContexts[b.size]
			if !r.adaptiveBit(&m.isSegmented[context]) {
				b.mix = mixWedge
				b.wedge = uint8(r.symbol(m.wedges[context][:], 15))
			}
		}
		b.maskSign = r.evenBit()
		return usesFilter
	}
	b.mix = mixAverage
	if t.sequence.weightedMix {
		order := t.header.order
		first := abs(t.sequence.distance(t.orders[b.references[0]], order))
		second := abs(t.sequence.distance(order, t.orders[b.references[1]]))
		if !r.adaptiveBit(&m.isAverage[near.average(first == second)]) {
			b.mix = mixWeighted
		}
	}
	return usesFilter
}

// readSingle reads the elements of a block with one reference. The result is true if the bitstream selects the interpolation filter.
//
// Parameters:
//   - near: the adjacent blocks.
//   - s: the features of the segment.
func (t *tileReader) readSingle(near surroundings, s *segment) (usesFilter bool) {
	b, m, r := t.block, &t.model.inter, &t.symbols
	hasFeature := s.skip || s.global
	b.references[1] = -1
	switch {
	case s.reference > 0:
		b.references[0] = int8(s.reference - 1)
	case !hasFeature:
		b.references[0] = t.readReference(near)
	}
	context := t.findVectors()
	list := &t.search.list
	switch {
	case !hasFeature && !r.adaptiveBit(&m.isNotNew[context&7]):
		usesFilter = true
		b.interMode = vectorNew
		v := list[t.readChoice(0)].vectors[0]
		if t.search.count <= 1 {
			v = v.rounded(t.header)
		}
		b.vectors[0] = t.addDifference(v, t.precision())
	case hasFeature || !r.adaptiveBit(&m.isNotGlobal[context>>3&1]):
		b.interMode = vectorGlobal
		b.vectors[0] = t.globalVector(b.references[0])
		usesFilter = min(t.width, t.height) == 1 || t.header.global[b.references[0]].kind == warpTranslation
	default:
		usesFilter = true
		b.interMode = vectorNearest
		choice := 0
		if r.adaptiveBit(&m.isNotNearest[context>>4&15]) {
			b.interMode = vectorNear
			choice = t.readChoice(1)
		}
		b.vectors[0] = list[choice].vectors[0]
		if choice < 2 {
			b.vectors[0] = b.vectors[0].rounded(t.header)
		}
	}

	group := modeContexts[b.size] - 1
	if t.sequence.interIntra && isOneOf(b.size, interIntraSizes) && r.adaptiveBit(&m.isInterIntra[group]) {
		b.interIntraMode = uint8(r.symbol(m.interIntraModes[group][:], 3))
		context := wedgeContexts[b.size]
		b.interIntra = interIntraBlend
		if r.adaptiveBit(&m.isInterIntraWedge[context]) {
			b.interIntra = interIntraWedge
			b.wedge = uint8(r.symbol(m.wedges[context][:], 15))
		}
		return usesFilter
	}
	return t.readMotionType(near) && usesFilter
}

// readMotionType reads the type of motion. The result is false for a warped motion.
//
// Parameters:
//   - near: the adjacent blocks.
func (t *tileReader) readMotionType(near surroundings) bool {
	b, h := t.block, t.header
	isWarpedGlobal := !h.integerVectors && b.interMode == vectorGlobal && h.global[b.references[0]].kind > warpTranslation
	if !h.motionModes || min(t.width, t.height) < 2 || isWarpedGlobal || !t.hasOverlap(near) {
		return true
	}
	t.findMatches(near)
	m, r := &t.model.inter, &t.symbols
	if t.scaled[b.references[0]] || h.integerVectors || !h.warpedMotion || t.matches == [2]uint64{} {
		if r.adaptiveBit(&m.isOverlapped[b.size]) {
			b.motion = motionOverlapped
		}
		return true
	}
	b.motion = uint8(r.symbol(m.motions[b.size][:], 2))
	if b.motion != motionWarped {
		return true
	}
	t.row.warps = append(t.row.warps, t.localWarp())
	return false
}

// hasOverlap tells if an adjacent block has motion.
//
// Parameters:
//   - near: the adjacent blocks.
func (t *tileReader) hasOverlap(near surroundings) bool {
	line, x, y := t.at()
	if near.left != nil {
		for i := range t.visibleY >> 1 {
			if t.left.units[y+1+2*i].intra == 0 {
				return true
			}
		}
	}
	if near.above != nil {
		for i := range t.visibleX >> 1 {
			if line.units[x+1+2*i].intra == 0 {
				return true
			}
		}
	}
	return false
}

// findMatches finds the adjacent blocks that have the same reference as the block and no other reference. The first element of
// matches is for the blocks above, and the second one is for the blocks at the left. Each element has one bit for each unit of 4
// samples where such a block starts. Bit 32 is for the block at the top right or at the top left.
//
// Parameters:
//   - near: the adjacent blocks.
func (t *tileReader) findMatches(near surroundings) {
	b := t.block
	t.matches = [2]uint64{}
	lines, x := t.vectors.lines[t.y&31+4:], t.x
	references := references2{b.references[0] + 1, -1}
	isAbove, isLeft := near.above != nil, near.left != nil
	hasCorner := isAbove && isLeft
	hasTopRight := max(t.width, t.height) < 32 && isAbove && x+t.width < t.vectors.columns.end && b.edges&topRight444 != 0
	count := 0
	// search finds the blocks along one side of the block. The result is false if there are sufficient blocks.
	search := func(side, size, visible int, at func(i int) *neighbor, length func(e *extent) uint8) bool {
		for i := 0; i < visible; {
			n := at(i)
			if n.references == references {
				t.matches[side] |= 1 << uint(i)
				if count++; count >= 8 {
					return false
				}
			}
			i += int(length(&blockExtents[n.size]))
		}
		return true
	}
	if isAbove {
		if !search(0, t.width, t.visibleX, func(i int) *neighbor { return &lines[0][x+i] }, func(e *extent) uint8 { return e.width }) {
			return
		}
		if width := int(blockExtents[lines[0][x].size].width); width >= t.width {
			offset := x & (width - 1)
			hasCorner = hasCorner && offset == 0
			hasTopRight = hasTopRight && width-offset <= t.width
		}
	}
	if isLeft {
		if !search(1, t.height, t.visibleY, func(i int) *neighbor { return &lines[1+i][x-1] }, func(e *extent) uint8 { return e.height }) {
			return
		}
		if height := int(blockExtents[lines[1][x-1].size].height); height >= t.height {
			hasCorner = hasCorner && t.y&(height-1) == 0
		}
	}
	if hasCorner && lines[0][x-1].references == references {
		t.matches[1] |= 1 << 32
		if count++; count >= 8 {
			return
		}
	}
	if hasTopRight && lines[0][x+t.width].references == references {
		t.matches[0] |= 1 << 32
	}
}

// localWarp finds the motion that agrees with the blocks in matches. The type of the motion is [warpNone] if there is no such motion.
func (t *tileReader) localWarp() warp {
	lines, x := t.vectors.lines[:], t.x
	top := t.y&31 + 4
	v := t.block.vectors[0]
	var pairs [8]samplePair
	count := 0
	// add adds a block. The position is relative to the current block. The signs give the direction from there to the middle.
	add := func(column, row int, signX, signY int32, n *neighbor) {
		if count == len(pairs) {
			return
		}
		size := &blockExtents[n.size]
		p := samplePair{fromX: 16*(2*int32(column)+signX*int32(size.width)) - 8, fromY: 16*(2*int32(row)+signY*int32(size.height)) - 8}
		p.toX, p.toY = p.fromX+int32(n.vectors[0].x), p.fromY+int32(n.vectors[0].y)
		pairs[count] = p
		count++
	}
	above, left := uint32(t.matches[0]), uint32(t.matches[1])
	hasCorner, hasTopRight := t.matches[1]>>32 != 0, t.matches[0]>>32 != 0
	if above == 1 && !hasCorner {
		n := &lines[top][x]
		add(-(x & (int(blockExtents[n.size].width) - 1)), 0, 1, -1, n)
	} else {
		for ; above != 0; above &= above - 1 {
			i := bits.TrailingZeros32(above)
			add(i, 0, 1, -1, &lines[top][x+i])
		}
	}
	if left == 1 && !hasCorner {
		n := &lines[top+1][x-1]
		offset := t.y & (int(blockExtents[n.size].height) - 1)
		add(0, -offset, -1, 1, &lines[top+1-offset][x-1])
	} else {
		for ; left != 0; left &= left - 1 {
			i := bits.TrailingZeros32(left)
			add(0, i, -1, 1, &lines[top+1+i][x-1])
		}
	}
	if hasCorner {
		add(0, 0, -1, -1, &lines[top][x-1])
	}
	if hasTopRight {
		add(t.width, 0, 1, -1, &lines[top][x+t.width])
	}

	w := noWarp
	list := similarPairs(pairs[:count], v, int32(4*clip(max(t.width, t.height), 4, 28)))
	if w.fit(list, v, t.x, t.y, t.width, t.height) && w.setShear() {
		w.kind = warpAffine
	}
	return w
}

// similarPairs removes the pairs whose motion is much different from a vector. It keeps a minimum of one pair.
//
// Parameters:
//   - pairs: the pairs. The function changes their order.
//   - v: the vector.
//   - most: the largest difference.
func similarPairs(pairs []samplePair, v vector, most int32) []samplePair {
	isSimilar := func(p *samplePair) bool {
		return abs(p.toX-p.fromX-int32(v.x))+abs(p.toY-p.fromY-int32(v.y)) <= most
	}
	n := len(pairs)
	for i := 0; i < n; i++ {
		if isSimilar(&pairs[i]) {
			continue
		}
		// Replace the pair by the last similar one.
		for n--; n > i && !isSimilar(&pairs[n]); n-- {
		}
		if n > i {
			pairs[i] = pairs[n]
		}
	}
	return pairs[:max(n, 1)]
}

// findAdjacent keeps the motion of the adjacent blocks that the second stage of the decoder uses.
//
// Parameters:
//   - near: the adjacent blocks.
func (t *tileReader) findAdjacent(near surroundings) {
	b := t.block
	line, x, y := t.at()
	lines := t.vectors.lines[y+4:]
	// add adds a block.
	add := func(n *neighbor, filter uint8, offset, length int) {
		t.row.adjacent = append(t.row.adjacent, adjacentMotion{n.references[0] - 1, filter, uint8(offset), uint8(length), n.vectors[0]})
	}
	pairOf := func(u *unitState) uint8 { return filterPairOf[u.filters[1]][u.filters[0]] }
	if b.motion == motionOverlapped {
		extent := &blockExtents[b.size]
		if near.above != nil {
			for i := 0; i < t.visibleX && b.above < min(extent.log2Width, 4); {
				n := &lines[0][t.x+i+1]
				step := clip(int(blockExtents[n.size].width), 2, 16)
				if n.references[0] > 0 {
					add(n, pairOf(&line.units[x+i+1]), i, min(step, t.width))
					b.above++
				}
				i += step
			}
		}
		if near.left != nil {
			for i := 0; i < t.visibleY && b.left < min(extent.log2Height, 4); {
				n := &lines[1+i+1][t.x-1]
				step := clip(int(blockExtents[n.size].height), 2, 16)
				if n.references[0] > 0 {
					add(n, pairOf(&t.left.units[y+i+1]), i, min(step, t.height))
					b.left++
				}
				i += step
			}
		}
		return
	}

	// A block of chroma samples can belong to more than one small block.
	isNarrow, isLow := t.width == t.smallX, t.height == t.smallY
	if !b.hasChroma || !isNarrow && !isLow {
		return
	}
	left, above := &lines[1][max(t.x-1, 0)], &lines[0][t.x]
	corner := &lines[0][max(t.x-1, 0)]
	if isNarrow && left.references[0] <= 0 || isLow && above.references[0] <= 0 || isNarrow && isLow && corner.references[0] <= 0 {
		return
	}
	if isNarrow && isLow {
		add(corner, t.cornerFilter, 0, 0)
	}
	if isNarrow {
		add(left, pairOf(&t.left.units[y]), 0, 0)
	}
	if isLow {
		add(above, pairOf(&line.units[x]), 0, 0)
	}
	b.borrows = uint8(number(isNarrow) + number(isLow) + number(isNarrow && isLow))
}
