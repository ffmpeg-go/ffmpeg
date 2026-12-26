// HEVC motion vectors
// Copyright (C) 2012 - 2013 Guillaume Martres
// Copyright (C) 2012 - 2013 Mickael Raulet
// Copyright (C) 2012 - 2013 Gildas Cocherel
// Copyright (C) 2012 - 2013 Wassim Hamidouche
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

// Ported to Go from libavcodec/hevc/mvs.c in FFmpeg 9.1.

package hevc

// vector is the distance between two blocks, in units of a quarter of a sample.
type vector struct{ x, y int16 }

// plus returns the sum of two vectors.
//
// Parameters:
//   - o: the other vector.
func (v vector) plus(o vector) vector { return vector{v.x + o.x, v.y + o.y} }

// These are the bits of [motion.lists].
const (
	firstList  = 1
	secondList = 2
	bothLists  = 3
)

// motion tells which areas of other pictures are similar to a block.
type motion struct {
	vectors    [2]vector
	references [2]int8 // The indexes in the lists of references.
	lists      uint8   // The lists that the block uses. It is zero for a block without motion.
}

// equal tells if two blocks have the same motion. The blocks must be in the same slice.
//
// Parameters:
//   - o: the motion of the other block.
func (m *motion) equal(o *motion) bool {
	if m.lists != o.lists {
		return false
	}
	for i := range m.vectors {
		if m.lists>>uint(i)&1 != 0 && (m.vectors[i] != o.vectors[i] || m.references[i] != o.references[i]) {
			return false
		}
	}
	return m.lists != 0
}

// scale changes the length of a vector.
//
// Parameters:
//   - from: the distance in time that belongs to the vector. It is not zero.
//   - to: the necessary distance in time.
func (v vector) scale(from, to int32) vector {
	from, to = min(max(from, -128), 127), min(max(to, -128), 127)
	half := from / 2
	if half < 0 {
		half = -half
	}
	inverse := (0x4000 + half) / from
	factor := min(max((to*inverse+32)>>6, -4096), 4095)
	part := func(n int16) int16 {
		product := factor * int32(n)
		if product < 0 {
			product++
		}
		return int16(min(max((product+127)>>8, -32768), 32767))
	}
	return vector{part(v.x), part(v.y)}
}

// neighbors tells which blocks adjacent to a prediction block are available.
type neighbors struct {
	left, above, aboveLeft, belowLeft bool
	aboveRight                        bool // The block to the right of the last column, in the row above.
	aboveRightInside                  bool // It is the same, but false if the block is outside the tile.
}

// findNeighbors finds out which blocks around a block are available.
//
// Parameters:
//   - x, y: the position in samples of luma.
//   - width, height: the size of the block.
func (t *tree) findNeighbors(x, y, width, height int) (n neighbors) {
	size := 1 << t.blockBits
	insideX, insideY := x&(size-1), y&(size-1)
	n.above, n.left = t.hasAbove || insideY != 0, t.hasLeft || insideX != 0
	n.aboveLeft = t.hasAboveLeft
	if insideX != 0 || insideY != 0 {
		n.aboveLeft = n.left && n.above
	}
	n.aboveRight = n.above
	if insideX+width == size {
		n.aboveRight = t.hasAboveRight && insideY == 0
	}
	n.aboveRightInside = n.aboveRight && x+width < t.endX
	n.belowLeft = n.left && y+height < t.endY
	return n
}

// isBefore tells if the stream has a block before the current block. The blocks must be in the same slice and tile.
//
// Parameters:
//   - x, y: the position of the current block.
//   - otherX, otherY: the position of the other block.
func (t *tree) isBefore(x, y, otherX, otherY int) bool {
	if otherY>>t.blockBits < y>>t.blockBits || otherX>>t.blockBits < x>>t.blockBits {
		return true
	}
	bits := t.transformBits[0]
	mask := 1<<(t.blockBits-bits) - 1
	return zOrder[otherY>>bits&mask][otherX>>bits&mask] <= zOrder[y>>bits&mask][x>>bits&mask]
}

// motionAt returns the motion at a position. The result is nil if the block at the position has no motion.
//
// Parameters:
//   - available: false if the block is not available.
//   - x, y: the position in samples of luma.
func (t *tree) motionAt(available bool, x, y int) *motion {
	if !available {
		return nil
	}
	m := &t.picture.motion[y>>2*t.unitColumns+x>>2]
	if m.lists == 0 {
		return nil
	}
	return m
}

// predictionBlock is a part of a coding block that has its own motion.
type predictionBlock struct {
	x, y, width, height int
	index               int // The number of the block in its coding block.
}

// sameAs tells if two pointers refer to blocks with the same motion.
//
// Parameters:
//   - a, b: the blocks. They can be nil.
func sameAs(a, b *motion) bool { return a != nil && b != nil && a.equal(b) }

// spatialCandidates finds the motion of the adjacent blocks for a block that has the motion of a different block. The result is the
// number of candidates.
//
// Parameters:
//   - b: the block.
//   - last: the number of the necessary candidate. The function can stop there.
//   - list: the output.
func (t *tree) spatialCandidates(b *predictionBlock, last int, list *[mostCandidates]motion) (count int) {
	level := uint(t.pps.Log2ParallelMergeLevelMinus2 + 2)
	n := t.findNeighbors(b.x, b.y, b.width, b.height)
	// The blocks of a group can find their motion at the same time. Thus, they cannot use the motion of each other.
	outsideGroup := func(x, y int) bool { return x>>level != b.x>>level || y>>level != b.y>>level }
	add := func(m *motion) bool {
		list[count] = *m
		count++
		return count > last
	}
	right, below := b.x+b.width, b.y+b.height

	partition := t.partition
	isSecondColumn := b.index == 1 && (partition == partColumns || partition == partColumnLeft || partition == partColumnRight)
	isSecondRow := b.index == 1 && (partition == partRows || partition == partRowAbove || partition == partRowBelow)
	left := t.motionAt(n.left && !isSecondColumn && outsideGroup(b.x-1, below-1), b.x-1, below-1)
	if left != nil && add(left) {
		return count
	}
	above := t.motionAt(n.above && !isSecondRow && outsideGroup(right-1, b.y-1), right-1, b.y-1)
	if above != nil && !sameAs(above, left) && add(above) {
		return count
	}
	available := n.aboveRight && right < t.width && t.isBefore(b.x, b.y, right, b.y-1) && outsideGroup(right, b.y-1)
	if m := t.motionAt(available, right, b.y-1); m != nil && !sameAs(m, above) && add(m) {
		return count
	}
	available = n.belowLeft && below < t.height && t.isBefore(b.x, b.y, b.x-1, below) && outsideGroup(b.x-1, below)
	if m := t.motionAt(available, b.x-1, below); m != nil && !sameAs(m, left) && add(m) {
		return count
	}
	m := t.motionAt(n.aboveLeft && outsideGroup(b.x-1, b.y-1), b.x-1, b.y-1)
	if m != nil && count != 4 && !sameAs(m, left) && !sameAs(m, above) {
		add(m)
	}
	return count
}

// mostCandidates is the largest number of candidates for the motion of a block.
const mostCandidates = 5

// candidatePairs gives the numbers of two candidates that the decoder combines.
var candidatePairs = [12][2]uint8{{0, 1}, {1, 0}, {0, 2}, {2, 0}, {1, 2}, {2, 1}, {0, 3}, {3, 0}, {1, 3}, {3, 1}, {2, 3}, {3, 2}}

// mergedMotion finds the motion of a block that has the motion of a different block.
//
// Parameters:
//   - b: the block.
//   - index: the number of the candidate.
func (t *tree) mergedMotion(b predictionBlock, index int) motion {
	isSmall := b.width+b.height == 12
	if t.pps.Log2ParallelMergeLevelMinus2 > 0 && t.size == 8 {
		b = predictionBlock{x: t.x, y: t.y, width: 8, height: 8} // All parts of the coding block have the same candidates.
	}
	m := t.candidate(&b, index)
	if m.lists == bothLists && isSmall {
		m.lists = firstList
	}
	return m
}

// candidate returns one candidate for the motion of a block.
//
// Parameters:
//   - b: the block.
//   - index: the number of the candidate.
func (t *tree) candidate(b *predictionBlock, index int) motion {
	var list [mostCandidates]motion
	count := t.spatialCandidates(b, index, &list)
	if count > index {
		return list[index]
	}
	s := t.slice
	most := s.candidates
	if s.usesTime && count < most {
		var m motion
		for i := range s.listCount() {
			if v, found := t.temporalVector(b, i, 0); found {
				m.vectors[i] = v
				m.lists |= firstList << uint(i)
			}
		}
		if m.lists != 0 {
			list[count] = m
			if count++; count > index {
				return m
			}
		}
	}

	if s.kind == sliceB && count > 1 && count < most {
		original := count
		for _, pair := range candidatePairs[:original*(original-1)] {
			if count == most {
				break
			}
			first, second := &list[pair[0]], &list[pair[1]]
			if first.lists&firstList == 0 || second.lists&secondList == 0 {
				continue
			}
			references := [2]int8{first.references[0], second.references[1]}
			if s.reference(0, references[0]).order == s.reference(1, references[1]).order && first.vectors[0] == second.vectors[1] {
				continue
			}
			list[count] = motion{[2]vector{first.vectors[0], second.vectors[1]}, references, bothLists}
			if count++; count > index {
				return list[index]
			}
		}
	}

	// The other candidates have no movement.
	m := motion{lists: firstList}
	references := s.counts[0]
	if s.kind == sliceB {
		m.lists, references = bothLists, min(references, s.counts[1])
	}
	if zero := index - count; zero < references {
		m.references = [2]int8{int8(zero), int8(zero)}
	}
	return m
}

// temporalVector finds the vector of the block at the same position in a different picture.
//
// Parameters:
//   - b: the block.
//   - list, index: the reference of the necessary vector.
func (t *tree) temporalVector(b *predictionBlock, list int, index int8) (v vector, found bool) {
	other := t.slice.collocated
	if other == nil {
		return v, false
	}
	const mask = ^15
	x, y := b.x+b.width, b.y+b.height
	if b.y>>t.blockBits == y>>t.blockBits && y < t.height && x < t.width {
		if v, found = t.vectorOf(other, x&mask, y&mask, list, index); found {
			return v, true
		}
	}
	return t.vectorOf(other, (b.x+b.width>>1)&mask, (b.y+b.height>>1)&mask, list, index)
}

// vectorOf changes the vector of a block in a different picture for the current picture.
//
// Parameters:
//   - other: the other picture.
//   - x, y: the position of the block.
//   - list, index: the reference of the necessary vector.
func (t *tree) vectorOf(other *picture, x, y, list int, index int8) (v vector, found bool) {
	other.rows.Wait(y + 1)
	m := &other.motion[y>>2*t.unitColumns+x>>2]
	if m.lists == 0 {
		return v, false
	}
	source := 0
	switch {
	case m.lists == secondList:
		source = 1
	case m.lists == bothLists && t.slice.onlyPast:
		source = list
	case m.lists == bothLists && t.slice.collocatedList == 0:
		source = 1
	}
	lists := &other.lists[other.owners[y>>t.blockBits*t.columns+x>>t.blockBits]]
	from, to := &lists.lists[source][m.references[source]&(mostListed-1)], t.slice.reference(list, index)
	if from.far != to.far {
		return v, false
	}
	v = m.vectors[source]
	distance, necessary := other.order-from.order, t.picture.order-to.order
	if !to.far && distance != necessary && distance != 0 {
		v = v.scale(distance, necessary)
	}
	return v, true
}

// adjacentVector finds the vector of one of several blocks for a reference.
//
// Parameters:
//   - blocks: the motion of the blocks. An element is nil if the block is not available.
//   - list, index: the reference.
//   - anyPicture: true to also use the vectors for other references. The function changes their length.
func (t *tree) adjacentVector(blocks []*motion, list int, index int8, anyPicture bool) (v vector, found bool) {
	to := t.slice.reference(list, index)
	for _, m := range blocks {
		if m == nil {
			continue
		}
		for _, source := range [2]int{list, 1 - list} {
			if m.lists>>uint(source)&1 == 0 {
				continue
			}
			from := t.slice.reference(source, m.references[source])
			switch {
			case from.order == to.order && !anyPicture:
				return m.vectors[source], true
			case !anyPicture || from.far != to.far:
				continue
			}
			v = m.vectors[source]
			if !to.far && from.order != to.order {
				distance := t.picture.order - from.order
				if distance == 0 {
					distance = 1
				}
				v = v.scale(distance, t.picture.order-to.order)
			}
			return v, true
		}
	}
	return v, false
}

// predictedVector finds a vector to which the stream has the difference.
//
// Parameters:
//   - b: the block.
//   - n: the available neighbors.
//   - list, index: the reference.
//   - second: true for the second candidate.
func (t *tree) predictedVector(b *predictionBlock, n *neighbors, list int, index int8, second bool) vector {
	right, below := b.x+b.width, b.y+b.height
	available := n.belowLeft && below < t.height && t.isBefore(b.x, b.y, b.x-1, below)
	leftBlocks := [2]*motion{t.motionAt(available, b.x-1, below), t.motionAt(n.left, b.x-1, below-1)}
	left, hasLeft := t.adjacentVector(leftBlocks[:], list, index, false)
	if !hasLeft {
		left, hasLeft = t.adjacentVector(leftBlocks[:], list, index, true)
	}

	available = n.aboveRight && right < t.width && t.isBefore(b.x, b.y, right, b.y-1)
	aboveBlocks := [3]*motion{
		t.motionAt(available, right, b.y-1), t.motionAt(n.above, right-1, b.y-1), t.motionAt(n.aboveLeft, b.x-1, b.y-1),
	}
	above, hasAbove := t.adjacentVector(aboveBlocks[:], list, index, false)
	if leftBlocks[0] == nil && leftBlocks[1] == nil {
		if hasAbove {
			left, hasLeft = above, true
		}
		above, hasAbove = t.adjacentVector(aboveBlocks[:], list, index, true)
	}

	var candidates [3]vector
	count := 0
	if hasLeft {
		candidates[count] = left
		count++
	}
	if hasAbove && (!hasLeft || left != above) {
		candidates[count] = above
		count++
	}
	wanted := 0
	if second {
		wanted = 1
	}
	if count == wanted && t.slice.usesTime {
		if v, found := t.temporalVector(b, list, index); found {
			return v
		}
	}
	return candidates[wanted]
}
