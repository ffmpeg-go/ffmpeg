// The movement of blocks between two frames.
// Copyright (c) 2014-2015 Michael Niedermayer <michaelni@gmx.at>
// Copyright (c) 2016 Davinder Singh (DSM_)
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

// Ported to Go from libavfilter/vf_minterpolate.c in FFmpeg 9.1.

package picture

import (
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

// movementFinder finds the movement of the blocks of a video for the filter minterpolate.
type movementFinder struct {
	search *motionSearch
	// tables contains the movements in the new frame and in the two frames before it, first from the past and then from the future.
	tables [3][2]motionTable
	// blocks contains the blocks of the picture in the middle between two frames.
	blocks []movingBlock
}

// movingBlock is a block of the picture in the middle between two frames.
type movingBlock struct {
	move    position // The movement from the first frame to the block.
	cost    uint64   // The difference between the two frames for this movement.
	group   int      // The number of the group of blocks with a similar movement.
	divided bool
	parts   []movingBlock // The four parts of the block. They are correct only if the block is divided.
	factors [4][4]uint32  // The factors for the weights of the pixels. Each factor is for a square with half of the width of the block.
}

// advance starts a new frame. The current tables become the tables of the frame before.
func (m *movementFinder) advance() {
	m.tables[0], m.tables[1], m.tables[2] = m.tables[2], m.tables[0], m.tables[1]
}

// findAll finds the movement of all blocks with the current function for the difference.
//
// Parameters:
//   - method: one of [searchMethods].
//   - direction: the index of the table.
func (m *movementFinder) findAll(method, direction int) {
	s, table := m.search, &m.tables[0][direction]
	for y := range table.rows {
		for x := range table.columns {
			if method >= searchZones {
				s.guessFromPicture(table, x, y, method == searchHexagons)
			}
			if method == searchZones {
				s.guessFromHistory(&m.tables[1][direction], &m.tables[2][direction], x, y)
			}
			block := position{x, y}.scale(s.size)
			*table.at(x, y) = s.find(block, searchMethods[method]).subtract(block)
		}
	}
}

// findBothWays finds the movement of the blocks of a frame.
//
// Parameters:
//   - frame: the frame.
//   - others: the frame before and the frame after.
//   - method: one of [searchMethods].
func (m *movementFinder) findBothWays(frame *avutil.Frame, others [2]*avutil.Frame, method int) {
	s, current := m.search, pixels.PlaneRows(frame)[0]
	for direction, picture := range others {
		other := pixels.PlaneRows(picture)[0]
		s.difference = func(block, found position, limit uint64) uint64 {
			cost := s.distanceCost(block, found)
			if cost >= limit {
				return cost
			}
			margin := s.size / 2
			low, high := position{margin, margin}, position{s.last.x - margin, s.last.y - margin}
			corner := position{-margin, -margin}
			block, found = block.limit(low, high).add(corner), found.limit(low, high).add(corner)
			return cost + compareBlocks(current, other, block, found, s.size+2*margin, limit-cost)
		}
		m.findAll(method, direction)
	}
}

// findSymmetric finds the movement through the blocks of the picture in the middle between two frames.
//
// Parameters:
//   - first, second: the frames.
//   - method: one of [searchMethods].
//   - adapts: calculate the factors for the weights.
//   - divides: divide the blocks at the edges of objects.
func (m *movementFinder) findSymmetric(first, second *avutil.Frame, method int, adapts, divides bool) {
	s, a, b := m.search, pixels.PlaneRows(first)[0], pixels.PlaneRows(second)[0]
	s.difference = func(block, found position, limit uint64) uint64 {
		return s.symmetricDifference(a, b, block, found, s.size/2, limit)
	}
	m.findAll(method, 0)
	table := &m.tables[0][0]
	// cost compares the two frames for a movement. This difference does not include the pixels around the block.
	cost := func(x, y int, move position) uint64 {
		block := position{x, y}.scale(s.size)
		return s.symmetricDifference(a, b, block, block.add(move), 0, 1<<64-1)
	}
	for i, move := range table.moves {
		block := &m.blocks[i]
		block.move, block.group, block.divided = move, 0, false
		if adapts {
			block.cost = cost(i%table.columns, i/table.columns, move)
		}
	}
	if divides {
		m.makeGroups()
		m.divideEdges()
	}
	if adapts {
		for i := range m.blocks {
			m.adapt(i%table.columns, i/table.columns, cost)
		}
	}
}

// distanceCost returns the cost of a movement that is different from the most probable movement.
//
// Parameters:
//   - block, found: the two positions of the movement.
func (s *motionSearch) distanceCost(block, found position) uint64 {
	d := found.subtract(block).subtract(s.guess)
	return uint64(max(d.x, -d.x)+max(d.y, -d.y)) * 64
}

// symmetricDifference compares two pictures for a movement through a block. The block moves by the same distance before and after it.
//
// Parameters:
//   - a, b: the pictures.
//   - block: the position of the block at the middle time.
//   - found: the position of the block in the first picture.
//   - margin: compare also this number of pixels around the block.
//   - limit: refer to [compareBlocks].
func (s *motionSearch) symmetricDifference(a, b pixels.RowSet, block, found position, margin int, limit uint64) uint64 {
	cost := s.distanceCost(block, found)
	if cost >= limit {
		return cost
	}
	low, high := position{margin, margin}, position{s.last.x - margin, s.last.y - margin}
	block = block.limit(low, high)
	far := position{min(block.x-low.x, high.x-block.x), min(block.y-low.y, high.y-block.y)}
	move := found.subtract(block).limit(far.scale(-1), far)
	block = block.subtract(low)
	return cost + compareBlocks(a, b, block.add(move), block.subtract(move), s.size+2*margin, limit-cost)
}

// limit returns the nearest position in a rectangle.
//
// Parameters:
//   - low, high: the first and the last position of the rectangle.
func (a position) limit(low, high position) position {
	return position{max(min(a.x, high.x), low.x), max(min(a.y, high.y), low.y)}
}

// adapt calculates the factors for the weights of a block. A block gets a small weight where the movement of the adjacent block is better.
//
// Parameters:
//   - x, y: the indexes of the block.
//   - cost: returns the difference for a movement of a block.
func (m *movementFinder) adapt(x, y int, cost func(x, y int, move position) uint64) {
	table := &m.tables[0][0]
	block := &m.blocks[y*table.columns+x]
	for i := range block.factors {
		for j := range block.factors[i] {
			// The first and the last squares are near the adjacent blocks.
			otherX, otherY := x+(j*2-3)/2, y+(i*2-3)/2
			factor := uint64(wholeTime)
			if (otherX != x || otherY != y) && table.at(otherX, otherY) != nil {
				if c := cost(otherX, otherY, block.move); c != 0 {
					factor = min(wholeTime*m.blocks[otherY*table.columns+otherX].cost/c, wholeTime)
				}
			}
			block.factors[i][j] = uint32(factor)
		}
	}
}

// adaptWindow multiplies the weights by the factors of the block.
//
// Parameters:
//   - dst: receives the weights.
//   - window: the weights.
//   - size: the width of the window. It is two times the width of the block.
func (b *movingBlock) adaptWindow(dst, window []uint32, size int) {
	quarter := size / 4
	for y := range size {
		factors := &b.factors[y/quarter]
		for j, factor := range factors {
			start := y*size + j*quarter
			for x := start; x < start+quarter; x++ {
				dst[x] = window[x] * factor / wholeTime
			}
		}
	}
}

// movementGroup contains the sum of the movements of a group of blocks.
type movementGroup struct {
	sum   position
	count int
}

// Constants for the groups of blocks.
const (
	mostGroups   = 128
	mostGroupGap = 4 // The largest difference between the movement of a block and the mean movement of its group.
)

// makeGroups divides the blocks into groups with a similar movement.
func (m *movementFinder) makeGroups() {
	var groups [mostGroups]movementGroup
	for i := range m.blocks {
		groups[0].sum = groups[0].sum.add(m.blocks[i].move)
	}
	groups[0].count = len(m.blocks)
	last := 0
	for changed := true; changed; {
		changed = false
		for i := range m.blocks {
			block := &m.blocks[i]
			old := &groups[block.group]
			if old.count < 2 {
				continue
			}
			d := position{old.sum.x / old.count, old.sum.y / old.count}.subtract(block.move)
			if max(d.x, -d.x) <= mostGroupGap && max(d.y, -d.y) <= mostGroupGap {
				continue
			}
			next := m.nextGroup(i)
			if next == block.group {
				next = last + 1
			}
			if next >= mostGroups {
				continue
			}
			groups[next].sum, groups[next].count = groups[next].sum.add(block.move), groups[next].count+1
			old.sum, old.count = old.sum.subtract(block.move), old.count-1
			block.group, last, changed = next, max(last, next), true
		}
	}
}

// nextGroup returns the smallest group of the blocks near a block that is larger than the group of the block. If there is no such group, the
// result is the group of the block.
//
// Parameters:
//   - index: the index of the block.
func (m *movementFinder) nextGroup(index int) int {
	const distance = 4
	table := &m.tables[0][0]
	group := m.blocks[index].group
	next := group
	x, y := index%table.columns, index/table.columns
	for row := max(y-distance, 0); row < min(y+distance+1, table.rows); row++ {
		for column := max(x-distance, 0); column < min(x+distance+1, table.columns); column++ {
			if other := m.blocks[row*table.columns+column].group; other > group && (other < next || next == group) {
				next = other
			}
		}
	}
	return next
}

// divideEdges divides the blocks between two groups.
func (m *movementFinder) divideEdges() {
	table := &m.tables[0][0]
	for y := 1; y < table.rows-1; y++ {
		for x := 1; x < table.columns-1; x++ {
			index := y*table.columns + x
			block := &m.blocks[index]
			for _, step := range [4]int{-table.columns, -1, 1, table.columns} {
				if block.group != m.blocks[index+step].group && block.group == m.blocks[index-step].group {
					m.divide(block, position{x, y}.scale(m.search.size), m.search.size)
				}
			}
		}
	}
}

// divide divides a block into four parts if each part has a much better movement.
//
// Parameters:
//   - block: the block.
//   - corner: the position of the block.
//   - size: the width of the block.
func (m *movementFinder) divide(block *movingBlock, corner position, size int) {
	s := m.search
	fullSize, fullReach := s.size, s.reach
	defer func() { s.size, s.reach = fullSize, fullReach }()
	s.size = size
	start := corner.add(block.move)
	cost := s.difference(corner, start, 1<<64-1)
	block.divided = false
	if cost == 0 {
		return
	}
	if block.parts == nil {
		block.parts = make([]movingBlock, len(partOffsets))
	}
	for i := range block.parts {
		part := &block.parts[i]
		s.size, s.reach, s.guess = size/2, 2, block.move
		part.move = s.find(start, searchMethods[6]).subtract(corner)
		if s.cost >= cost/4 {
			return
		}
		part.divided = false
		if size > 2 {
			m.divide(part, corner.add(partOffsets[i].scale(size/2)), size/2)
		}
	}
	block.divided = true
}
