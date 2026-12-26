// dav1d, prediction of the vectors
// Copyright © 2020, VideoLAN and dav1d authors
// Copyright © 2020, Two Orioles, LLC
// Copyright © 2018, VideoLAN and dav1d authors
// Copyright © 2018, Two Orioles, LLC
// The file COPYING has the licence.

// Ported to Go from src/refmvs.c, src/refmvs.h and src/env.h in dav1d 1.6.0.

package dav1d

// neighbor has the motion of a unit with 4x4 samples. The decoder uses it for the prediction of later vectors.
type neighbor struct {
	vectors    [2]vector
	references references2
	size       uint8 // The size of the block.
	isGlobal   bool  // The block uses the motion of the full frame, which is not only a translation.
	isNew      bool  // The bitstream contains the vector of the block.
}

// references2 has the numbers of the two references of a block, from 1 to 7. The first number is 0 for a block without motion.
// The second number is -1 for one reference and 0 for a mix with a prediction from adjacent samples.
type references2 [2]int8

// storedVector is the motion of a unit with 8x8 samples in a decoded frame.
type storedVector struct {
	vector
	reference uint8 // The number of the reference from 1, or 0 if there is no motion. In a projection it is the distance.
}

// candidate is a possible prediction of the vectors of a block.
type candidate struct {
	vectors [2]vector
	weight  int
}

// nearestWeight is the additional weight of a candidate that is adjacent to the block.
const nearestWeight = 640

// candidates has the possible predictions, with the best prediction first.
type candidates struct {
	list  [8]candidate
	count int
}

// add adds weight to a candidate. A new candidate goes to the end of the list, if there is space.
//
// Parameters:
//   - vectors: the vectors. The second one is zero for one reference.
//   - weight: the weight.
func (c *candidates) add(vectors [2]vector, weight int) {
	for i := range c.list[:c.count] {
		if c.list[i].vectors == vectors {
			c.list[i].weight += weight
			return
		}
	}
	if c.count < len(c.list) {
		c.list[c.count] = candidate{vectors, weight}
		c.count++
	}
}

// sort puts the candidates with the largest weights first. The order of equal weights does not change.
//
// Parameters:
//   - start, end: the candidates to sort.
func (c *candidates) sort(start, end int) {
	for i := start + 1; i < end; i++ {
		moved := c.list[i]
		k := i
		for ; k > start && moved.weight > c.list[k-1].weight; k-- {
			c.list[k] = c.list[k-1]
		}
		c.list[k] = moved
	}
}

// choiceContext returns the context for the element that tells if a later candidate is better.
//
// Parameters:
//   - i: the index of the candidate.
func (c *candidates) choiceContext(i int) int {
	next := number(c.list[i+1].weight < nearestWeight)
	if c.list[i].weight >= nearestWeight {
		return next
	}
	return 2 * next
}

// projection describes how the vectors of a decoded frame go to the present frame.
type projection struct {
	reference int               // The reference that contains the vectors.
	usable    bool              // The distance is not too large.
	distance  int               // The distance of the reference from the present frame.
	distances [references]uint8 // The distances of the reference from its references. The value 0 is for an unusable distance.
}

// motionFrame has the data to predict the vectors of one frame.
type motionFrame struct {
	header            *frameHeader
	columns4, rows4   int // The size of the frame in units of 4 samples. The numbers are even.
	stride            int // The distance between rows of units with 8x8 samples.
	isAfter, isBefore [references]bool
	distances         [references]int
	projections       []projection
	output            []storedVector             // The vectors for later frames.
	stored            [references][]storedVector // The vectors of the references. A list is empty if it is not available.

	rows      []neighbor     // 35 rows of units with 4x4 samples.
	projected []storedVector // 16 rows of units with 8x8 samples.
	storage   [3]projection
}

// vectorRows is the number of rows of units that the decoder keeps: one superblock and three rows above it.
const vectorRows = 32 + 3

// reset prepares the data for a frame.
//
// Parameters:
//   - s: the sequence header.
//   - h: the frame header.
//   - orders: the positions of the references in the display order.
//   - further: the positions of the references of each reference.
//
// The fields output and stored must contain the correct data before the call.
func (m *motionFrame) reset(s *sequenceHeader, h *frameHeader, orders [references]int, further *[references][references]int) {
	m.header = h
	m.stride = (h.codedWidth + 127) &^ 127 >> 3
	m.columns4, m.rows4 = (h.codedWidth+7)>>3<<1, (h.height+7)>>3<<1
	m.rows = sized(m.rows, vectorRows*2*m.stride)
	m.projected = sized(m.projected, 16*m.stride)
	for i, order := range orders {
		d := s.distance(order, h.order)
		m.isAfter[i], m.isBefore[i] = d > 0, d < 0
		m.distances[i] = clip(s.distance(h.order, order), -31, 31)
	}
	m.projections = m.storage[:0]
	if !h.storedVectors || s.orderBits == 0 {
		return
	}
	add := func(reference int) { m.projections = append(m.projections, projection{reference: reference}) }
	total := 2
	if m.stored[0] != nil && further[0][6] != orders[3] {
		add(0)
		total = 3
	}
	for reference := 4; reference < 7; reference++ {
		if m.stored[reference] != nil && m.isAfter[reference] && (reference < 6 || len(m.projections) < total) {
			add(reference)
		}
	}
	if m.stored[1] != nil && len(m.projections) < total {
		add(1)
	}
	for i := range m.projections {
		p := &m.projections[i]
		order := orders[p.reference]
		p.distance = s.distance(order, h.order)
		if p.reference < 4 {
			p.distance = -p.distance
		}
		p.usable = abs(p.distance) <= 31
		for i, next := range further[p.reference] {
			if d := s.distance(order, next); d >= 0 && d <= 31 {
				p.distances[i] = uint8(d)
			}
		}
	}
}

// sized returns a list with a specified length. The function uses the memory of the list again if it is sufficient. The list can
// contain old values.
//
// Parameters:
//   - list: the list.
//   - n: the length.
func sized[T any](list []T, n int) []T {
	if cap(list) < n {
		return make([]T, n)
	}
	return list[:n]
}

// projectionFactors has 16384 divided by the distance.
var projectionFactors = [32]int32{0, 16384, 8192, 5461, 4096, 3276, 2730, 2340, 2048, 1820, 1638, 1489, 1365, 1260, 1170, 1092,
	1024, 963, 910, 862, 819, 780, 744, 712, 682, 655, 630, 606, 585, 564, 546, 528}

// projected returns the vector for a different distance.
//
// Parameters:
//   - to: the new distance.
//   - from: the distance of the vector.
func (v vector) projected(to, from int) vector {
	factor := int32(to) * projectionFactors[from]
	at := func(v int16) int16 {
		p := int32(v) * factor
		return int16(clip((p+8192+p>>31)>>14, -0x3fff, 0x3fff))
	}
	return vector{at(v.y), at(v.x)}
}

// whole returns the vector with a precision of one sample.
func (v vector) whole() vector {
	return vector{(v.y - v.y>>15 + 3) &^ 7, (v.x - v.x>>15 + 3) &^ 7}
}

// rounded returns the vector with the precision of the frame.
//
// Parameters:
//   - h: the frame header.
func (v vector) rounded(h *frameHeader) vector {
	switch {
	case h.integerVectors:
		return v.whole()
	case !h.eighths:
		return vector{(v.y - v.y>>15) &^ 1, (v.x - v.x>>15) &^ 1}
	}
	return v
}

// isFar tells if the difference of two vectors is two samples or more.
//
// Parameters:
//   - w: the other vector.
func (v vector) isFar(w vector) bool {
	return abs(int(v.x)-int(w.x))|abs(int(v.y)-int(w.y)) >= 16
}

// negatedIf returns the vector with the opposite direction if the condition is true.
//
// Parameters:
//   - condition: the condition.
func (v vector) negatedIf(condition bool) vector {
	if condition {
		return vector{-v.y, -v.x}
	}
	return v
}

// limited returns the vector with the components changed to the nearest values between two limits.
//
// Parameters:
//   - low, high: the limits.
func (v vector) limited(low, high [2]int32) vector {
	return vector{int16(clip(int32(v.y), low[0], high[0])), int16(clip(int32(v.x), low[1], high[1]))}
}

// span is a range of units.
type span struct{ start, end int }

// motionTile has the data to predict the vectors in one row of superblocks of a tile.
type motionTile struct {
	*motionFrame
	lines         [vectorRows + 2][]neighbor // The rows of units. The first five elements are above the superblock.
	columns, rows span                       // The position of the tile in units of 4 samples.
}

// startRow prepares the data for a row of superblocks.
//
// Parameters:
//   - row: the row of superblocks.
//   - size: the size of a superblock in units of 4 samples.
func (t *motionTile) startRow(row, size int) {
	stride := 2 * t.stride
	next := 0
	take := func() []neighbor {
		next += stride
		return t.motionFrame.rows[next-stride : next]
	}
	offset := size * row & 16
	for i := range size {
		t.lines[offset+5+i] = take()
	}
	for i := 0; i <= 4; i += 2 {
		t.lines[offset+i] = take()
	}
	if row&1 != 0 {
		// The last rows of the superblock become the rows above the next superblock.
		for i := 0; i <= 4; i += 2 {
			a, b := &t.lines[offset+i], &t.lines[offset+size+i]
			*a, *b = *b, *a
		}
	}
}

// fill sets the motion of all units of a block.
//
// Parameters:
//   - n: the motion.
//   - x, y: the position of the block in units of 4 samples.
//   - width, height: the size of the block in units of 4 samples.
func (t *motionTile) fill(n neighbor, x, y, width, height int) {
	for i := range height {
		row := t.lines[y&31+5+i][x : x+width]
		for k := range row {
			row[k] = n
		}
	}
}

// vectorSearch finds the candidates for the vectors of a block.
type vectorSearch struct {
	*candidates
	references references2
	global     [2]vector // The motion of the full frame, or invalidVector if it is not more than a translation.
	isNew      bool      // The bitstream contains the vector of an adjacent block.
	isMatch    bool      // A block near the block has the same references.
}

// addBlock adds the vectors of a different block if it has the same references.
//
// Parameters:
//   - n: the motion of the other block.
//   - weight: the weight.
func (s *vectorSearch) addBlock(n *neighbor, weight int) {
	vectors := n.vectors
	if s.references[1] == -1 {
		switch s.references[0] {
		case n.references[0]:
		case n.references[1]:
			vectors[0] = vectors[1]
		default:
			return
		}
		vectors[1] = vector{}
		if n.isGlobal && !s.global[0].isInvalid() {
			vectors[0] = s.global[0]
		}
		if vectors[0] == invalidVector {
			return
		}
	} else {
		if n.references != s.references {
			return
		}
		for i, g := range s.global {
			if n.isGlobal && !g.isInvalid() {
				vectors[i] = g
			}
		}
	}
	s.isMatch = true
	s.isNew = s.isNew || n.isNew
	s.add(vectors, weight)
}

// addRow adds the vectors of the blocks in a row above the block. It returns the number of rows with the same blocks.
//
// Parameters:
//   - row: the row, from the left side of the block.
//   - width: the width of the block in units.
//   - visible: the width of the block that is in the tile. It is not more than 16.
//   - rows: the number of the available rows.
//   - step: the smallest distance between two blocks.
func (s *vectorSearch) addRow(row []neighbor, width, visible, rows, step int) int {
	first := &row[0]
	size := blockExtents[first.size]
	if width <= int(size.width) {
		weight := 2
		if width > 1 {
			weight = max(2, min(2*rows, int(size.height)))
		}
		s.addBlock(first, max(step, width)*weight)
		return weight >> 1
	}
	for x := 0; x < visible; {
		n := &row[x]
		length := max(step, int(blockExtents[n.size].width))
		s.addBlock(n, length*2)
		x += length
	}
	return 1
}

// addColumn adds the vectors of the blocks in a column at the left of the block. It returns the number of columns with the same
// blocks.
//
// Parameters:
//   - lines: the rows of units, from the top of the block.
//   - x: the position of the column.
//   - height: the height of the block in units.
//   - visible: the height of the block that is in the tile. It is not more than 16.
//   - columns: the number of the available columns.
//   - step: the smallest distance between two blocks.
func (s *vectorSearch) addColumn(lines [][]neighbor, x, height, visible, columns, step int) int {
	first := &lines[0][x]
	size := blockExtents[first.size]
	if height <= int(size.height) {
		weight := 2
		if height > 1 {
			weight = max(2, min(2*columns, int(size.width)))
		}
		s.addBlock(first, max(step, height)*weight)
		return weight >> 1
	}
	for y := 0; y < visible; {
		n := &lines[y][x]
		length := max(step, int(blockExtents[n.size].height))
		s.addBlock(n, length*2)
		y += length
	}
	return 1
}

// addStored adds the vectors that come from a decoded frame.
//
// Parameters:
//   - m: the data of the frame.
//   - v: the vector.
//   - weight: the weight.
func (s *vectorSearch) addStored(m *motionFrame, v storedVector, weight int) {
	if v.isInvalid() {
		return
	}
	var vectors [2]vector
	for i, reference := range s.references {
		if reference > 0 {
			vectors[i] = v.projected(m.distances[reference-1], int(v.reference)).rounded(m.header)
		}
	}
	s.add(vectors, weight)
}

// find finds the candidates for the vectors of a block. It returns the context for the elements that select the mode.
//
// Parameters:
//   - c: receives the candidates.
//   - references: the references of the block.
//   - size: the size of the block.
//   - hasTopRight: true if the samples above the block and to the right of it are available.
//   - x, y: the position of the block in units of 4 samples.
func (t *motionTile) find(c *candidates, references references2, size uint8, hasTopRight bool, x, y int) (context int) {
	width, height := int(blockExtents[size].width), int(blockExtents[size].height)
	visibleX, visibleY := min(width, 16, t.columns.end-x), min(height, 16, t.rows.end-y)
	c.count = 0
	s := vectorSearch{candidates: c, references: references, global: [2]vector{invalidVector, invalidVector}}
	var global [2]vector
	for i, reference := range references {
		if reference <= 0 {
			continue
		}
		w := &t.header.global[reference-1]
		global[i] = w.vectorAt(x, y, width, height, t.header)
		if w.kind > warpTranslation {
			s.global[i] = global[i]
		}
	}

	// Add the blocks that touch the block.
	stepX, stepY := 1, 1
	if width >= 16 {
		stepX = 4
	}
	if height >= 16 {
		stepY = 4
	}
	hasTop, hasLeft := y > t.rows.start, x > t.columns.start
	lines := t.lines[y&31+5:]
	above := t.lines[y&31+4]
	var mostRows, mostColumns, rows, columns int
	if hasTop {
		mostRows = min((y-t.rows.start+1)>>1, 2+number(height > 1))
		rows = s.addRow(above[x:], width, visibleX, mostRows, stepX)
	}
	matchesRow := s.isMatch
	s.isMatch = false
	if hasLeft {
		mostColumns = min((x-t.columns.start+1)>>1, 2+number(width > 1))
		columns = s.addColumn(lines, x-1, height, visibleY, mostColumns, stepY)
	}
	matchesColumn := s.isMatch
	if hasTop && hasTopRight && max(width, height) <= 16 && width+x < t.columns.end {
		s.isMatch = false
		s.addBlock(&above[x+width], 4)
		matchesRow = matchesRow || s.isMatch
	}
	nearestMatches := number(matchesRow) + number(matchesColumn)
	nearest := c.count
	for i := range c.list[:nearest] {
		c.list[i].weight += nearestWeight
	}
	isNew := number(s.isNew)

	globalContext := number(t.header.storedVectors)
	if len(t.projections) > 0 {
		globalContext = t.addProjected(&s, global[0], x, y, width, height, visibleX, visibleY)
	}

	// Add the blocks that do not touch the block.
	s.isMatch = false
	if hasTop && hasLeft {
		s.addBlock(&above[x-1], 4)
	}
	matchesRow = matchesRow || s.isMatch
	stepX, stepY = max(stepX, 2), max(stepY, 2)
	for n := 2; n <= 3; n++ {
		if hasTop && n > rows && n <= mostRows {
			s.isMatch = false
			row := t.lines[(y&31-2*n+1)|1+5]
			rows += s.addRow(row[x|1:], width, visibleX, 1+mostRows-n, stepX)
			matchesRow = matchesRow || s.isMatch
		}
		if hasLeft && n > columns && n <= mostColumns {
			s.isMatch = false
			columns += s.addColumn(t.lines[y&31|1+5:], (x-n*2+1)|1, height, visibleY, 1+mostColumns-n, stepY)
			matchesColumn = matchesColumn || s.isMatch
		}
	}

	matches := number(matchesRow) + number(matchesColumn)
	var nearContext, newContext int
	switch nearestMatches {
	case 0:
		nearContext, newContext = min(2, matches), number(matches > 0)
	case 1:
		nearContext, newContext = min(matches*3, 4), 3-isNew
	case 2:
		nearContext, newContext = 5, 5-isNew
	}

	c.sort(0, nearest)
	c.sort(nearest, c.count)

	low := [2]int32{int32(-(y + height + 4) * 32), int32(-(x + width + 4) * 32)}
	high := [2]int32{int32((t.rows4 - y + 4) * 32), int32((t.columns4 - x + 4) * 32)}
	shorter := min(visibleX, visibleY)
	if references[1] > 0 {
		if c.count < 2 {
			e := extension{references: references, isAfter: &t.isAfter}
			if hasTop {
				for i := 0; i < shorter; i += int(blockExtents[above[x+i].size].width) {
					e.addPair(&above[x+i])
				}
			}
			if hasLeft {
				for i := 0; i < shorter; i += int(blockExtents[lines[i][x-1].size].height) {
					e.addPair(&lines[i][x-1])
				}
			}
			e.finish(c, global)
		}
		for i := range c.list[:c.count] {
			l := &c.list[i]
			l.vectors = [2]vector{l.vectors[0].limited(low, high), l.vectors[1].limited(low, high)}
		}
		switch nearContext >> 1 {
		case 0:
			return min(newContext, 1)
		case 1:
			return 1 + min(newContext, 3)
		}
		return clip(3+newContext, 4, 7)
	}

	if c.count < 2 && references[0] > 0 {
		isAfter := t.isAfter[references[0]-1]
		if hasTop {
			for i := 0; i < shorter && c.count < 2; i += int(blockExtents[above[x+i].size].width) {
				c.addOther(&above[x+i], isAfter, &t.isAfter)
			}
		}
		if hasLeft {
			for i := 0; i < shorter && c.count < 2; i += int(blockExtents[lines[i][x-1].size].height) {
				c.addOther(&lines[i][x-1], isAfter, &t.isAfter)
			}
		}
	}
	for i := range c.list[:c.count] {
		c.list[i].vectors[0] = c.list[i].vectors[0].limited(low, high)
	}
	for i := c.count; i < 2; i++ {
		c.list[i].vectors[0] = global[0]
	}
	return nearContext<<4 | globalContext<<3 | newContext
}

// addProjected adds the vectors of the decoded frames. It returns the context for the motion of the full frame.
//
// Parameters:
//   - s: the search.
//   - global: the motion of the full frame for the first reference.
//   - x, y: the position of the block in units of 4 samples.
//   - width, height: the size of the block in units of 4 samples.
//   - visibleX, visibleY: the size of the part that is in the tile.
func (t *motionTile) addProjected(s *vectorSearch, global vector, x, y, width, height, visibleX, visibleY int) (context int) {
	x8, y8 := x>>1, y>>1
	stepX, stepY := 1, 1
	if width >= 16 {
		stepX = 2
	}
	if height >= 16 {
		stepY = 2
	}
	columns, rows := min((visibleX+1)>>1, 8), min((visibleY+1)>>1, 8)
	at := func(row, column int) storedVector { return t.projected[row*t.stride+column] }
	first := at(y8&15, x8)
	context = 1
	if !first.isInvalid() {
		v := first.projected(t.distances[s.references[0]-1], int(first.reference)).rounded(t.header)
		context = number(v.isFar(global))
	}

	// Add equal vectors that follow each other in one step.
	last, count := first, 0
	for row := 0; row < rows; row += stepY {
		line := t.projected[(y8&15+row)*t.stride+x8:][:columns]
		for column := 0; column < columns; column += stepX {
			if line[column] != last {
				s.addStored(t.motionFrame, last, 2*count)
				last, count = line[column], 0
			}
			count++
		}
	}
	s.addStored(t.motionFrame, last, 2*count)

	if min(width, height) < 2 || max(width, height) >= 16 {
		return context
	}
	width8, height8 := width>>1, height>>1
	bottom, right := y8+height8, x8+width8
	below, isLower := y8&15+height8, bottom < min(t.rows.end>>1, y8&^7+8)
	if isLower && x8-1 >= max(t.columns.start>>1, x8&^7) {
		s.addStored(t.motionFrame, at(below, x8-1), 2)
	}
	if right < min(t.columns.end>>1, x8&^7+8) {
		if isLower {
			s.addStored(t.motionFrame, at(below, right), 2)
		}
		if bottom-1 < min(t.rows.end>>1, y8&^7+8) {
			s.addStored(t.motionFrame, at(below-1, right), 2)
		}
	}
	return context
}

// addOther adds the vectors of a block that has a different reference.
//
// Parameters:
//   - n: the motion of the block.
//   - isAfter: true if the reference is after the present frame in the display order.
//   - all: the same property for all references.
func (c *candidates) addOther(n *neighbor, isAfter bool, all *[references]bool) {
	for i, reference := range n.references {
		if reference <= 0 {
			break
		}
		v := n.vectors[i].negatedIf(isAfter != all[reference-1])
		isKnown := false
		for k := range c.list[:c.count] {
			isKnown = isKnown || c.list[k].vectors[0] == v
		}
		if !isKnown {
			c.list[c.count] = candidate{[2]vector{v}, 2}
			c.count++
		}
	}
}

// extension finds more candidates for a pair of references. The vectors come from blocks that have only one of the references.
type extension struct {
	references references2
	isAfter    *[references]bool
	same       [2][2]vector // The vectors with the same reference, for the two references of the block.
	sameCount  [2]int
	other      [2][2]vector // The vectors with a different reference.
	otherCount [2]int
}

// addPair adds the vectors of a block.
//
// Parameters:
//   - n: the motion of the block.
func (e *extension) addPair(n *neighbor) {
	for i, reference := range n.references {
		if reference <= 0 {
			break
		}
		v := n.vectors[i]
		isKnown := false
		for k, wanted := range e.references {
			if !isKnown && reference == wanted {
				isKnown = true
				if e.sameCount[k] < 2 {
					e.same[k][e.sameCount[k]] = v
					e.sameCount[k]++
				}
			} else if e.otherCount[k] < 2 {
				e.other[k][e.otherCount[k]] = v.negatedIf(e.isAfter[wanted-1] != e.isAfter[reference-1])
				e.otherCount[k]++
			}
		}
	}
}

// finish puts the vectors in the list of candidates. The list then has two candidates.
//
// Parameters:
//   - c: the list.
//   - global: the motion of the full frame. It replaces missing vectors.
func (e *extension) finish(c *candidates, global [2]vector) {
	var pairs [2][2]vector
	for k := range e.references {
		var found [6]vector
		n := copy(found[:], e.same[k][:e.sameCount[k]])
		n += copy(found[n:], e.other[k][:e.otherCount[k]])
		found[n], found[n+1] = global[k], global[k]
		pairs[0][k], pairs[1][k] = found[0], found[1]
	}
	if c.count == 1 {
		// The second candidate must be different from the first one.
		if c.list[0].vectors == pairs[0] {
			pairs[0] = pairs[1]
		}
		c.list[1] = candidate{pairs[0], 2}
	} else {
		c.list[0], c.list[1] = candidate{pairs[0], 2}, candidate{pairs[1], 2}
	}
	c.count = 2
}

// project calculates where the vectors of the decoded frames go in the present frame.
//
// Parameters:
//   - columns, rows: the area in units of 8 samples. It has not more than 16 rows.
func (m *motionFrame) project(columns, rows span) {
	rows.end = min(rows.end, m.rows4>>1)
	first, last := max(columns.start-8, 0), min(columns.end+8, m.columns4>>1)
	for y := rows.start; y < rows.end; y++ {
		line := m.projected[y&15*m.stride:][columns.start:columns.end]
		for i := range line {
			line[i] = storedVector{vector: invalidVector}
		}
	}
	for i := range m.projections {
		p := &m.projections[i]
		if !p.usable {
			continue
		}
		// The sign of the movement depends on the direction of the reference.
		sign := int16(-1)
		if p.reference >= 4 {
			sign = 0
		}
		// moved returns the position of a unit after the movement.
		moved := func(position int, v int16) int {
			distance := int(abs(int32(v)) >> 6)
			if v^sign < 0 {
				return position - distance
			}
			return position + distance
		}
		for y := rows.start; y < rows.end; y++ {
			line := m.stored[p.reference][y*m.stride:][:last]
			top, bottom := max(y&^7, rows.start), min(y&^7+8, rows.end)
			for x := first; x < last; {
				v := line[x]
				end := x + 1
				for end < last && line[end] == v {
					end++
				}
				start := x
				x = end
				if v.reference == 0 || p.distances[v.reference-1] == 0 {
					continue
				}
				distance := p.distances[v.reference-1]
				offset := v.projected(p.distance, int(distance))
				toY := moved(y, offset.y)
				if toY < top || toY >= bottom {
					continue
				}
				output := m.projected[toY&15*m.stride:][:m.stride]
				toX := moved(start, offset.x)
				for from := start; from < end; from++ {
					if toX >= max(from&^7-8, columns.start) && toX < min(from&^7+16, columns.end) {
						output[toX] = storedVector{v.vector, distance}
					}
					toX++
				}
			}
		}
	}
}

// store keeps the vectors of an area for later frames.
//
// Parameters:
//   - columns, rows: the area in units of 8 samples. It has not more than 16 rows.
func (t *motionTile) store(columns, rows span) {
	rows.end, columns.end = min(rows.end, t.rows4>>1), min(columns.end, t.columns4>>1)
	for y := rows.start; y < rows.end; y++ {
		line := t.lines[y&15*2+6]
		output := t.output[y*t.stride:][:t.stride]
		for x := columns.start; x < columns.end; {
			n := &line[x*2+1]
			var v storedVector
			for i := 1; i >= 0; i-- {
				if r := n.references[i]; r > 0 && t.isBefore[r-1] && abs(int(n.vectors[i].y))|abs(int(n.vectors[i].x)) < 4096 {
					v = storedVector{n.vectors[i], uint8(r)}
					break
				}
			}
			for range (int(blockExtents[n.size].width) + 1) >> 1 {
				output[x] = v
				x++
			}
		}
	}
}
