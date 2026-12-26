// The prediction of motion vectors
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

// Ported to Go from common/mvpred.c in x264 core 165, commit b35605ac.

package x264

// neighborVectors has the vectors and the references of the three neighbors for a prediction.
type neighborVectors struct {
	references [3]int8 // The left, top, and top right neighbors.
	vectors    [3]vector
}

// load gets the neighbors of a block.
//
// Parameters:
//   - c: the cache.
//   - list: the list.
//   - at: the position of the block.
//   - width: the width of the block in units of four pixels.
func (n *neighborVectors) load(c *cache, list, at, width int) {
	references, vectors := &c.reference[list], &c.vectors[list]
	n.references = [3]int8{references[at-1], references[at-8], references[at-8+width]}
	n.vectors = [3]vector{vectors[at-1], vectors[at-8], vectors[at-8+width]}
}

// useTopLeft replaces the top right neighbor with the top left neighbor.
//
// Parameters: refer to [neighborVectors.load].
func (n *neighborVectors) useTopLeft(c *cache, list, at int) {
	n.references[2], n.vectors[2] = c.reference[list][at-9], c.vectors[list][at-9]
}

// predict returns the predicted vector.
//
// Parameters:
//   - reference: the reference picture of the block.
func (n *neighborVectors) predict(reference int8) vector {
	count, found := 0, 0
	for i, r := range n.references {
		if r == reference {
			count++
			found = i
		}
	}
	switch {
	case count == 1:
		return n.vectors[found]
	case count == 0 && n.references[1] == -2 && n.references[2] == -2 && n.references[0] != -2:
		return n.vectors[0]
	}
	return medianVector(n.vectors[0], n.vectors[1], n.vectors[2])
}

// predictVector returns the predicted vector of a block.
//
// Parameters:
//   - list: the list.
//   - index: the first 4x4 block.
//   - width: the width of the block in units of four pixels.
func (h *coder[P]) predictVector(list, index, width int) vector {
	mb := &h.mb
	c := &mb.cache
	at := int(cacheIndex[index])
	reference := c.reference[list][at]
	var n neighborVectors
	n.load(c, list, at, width)
	if index&3 >= 2+width&1 || n.references[2] == -2 {
		// The block at the top right is not available, or it is later in the stream.
		n.useTopLeft(c, list, at)
		if h.header.mbaff && c.reference[list][cacheStart-1] != -2 && mb.interlaced != mb.fields[mb.left[0]] {
			if i := [16]int{2: 1, 8: 2, 10: 3}[index]; i > 0 {
				n.references[2], n.vectors[2] = c.topRightReferences[list][i-1], c.topRightVectors[list][i-1]
			}
		}
	}
	// A large partition uses one neighbor first.
	first := -1
	switch mb.partition {
	case part16x8:
		first = pick(index == 0, 1, 0)
	case part8x16:
		first = pick(index == 0, 0, 2)
	}
	if first >= 0 && n.references[first] == reference {
		return n.vectors[first]
	}
	return n.predict(reference)
}

// predictVector16 returns the predicted vector of a 16x16 block.
//
// Parameters:
//   - list, reference: the reference picture.
func (h *coder[P]) predictVector16(list, reference int) vector {
	var n neighborVectors
	n.load(&h.mb.cache, list, cacheStart, 4)
	if n.references[2] == -2 {
		n.useTopLeft(&h.mb.cache, list, cacheStart)
	}
	return n.predict(int8(reference))
}

// predictSkipVector returns the vector of a macroblock without data in a P slice.
func (h *coder[P]) predictSkipVector() vector {
	c := &h.mb.cache
	for _, at := range [2]int{cacheStart - 1, cacheStart - 8} {
		if r := c.reference[0][at]; r == -2 || r == 0 && c.vectors[0][at] == (vector{}) {
			return vector{}
		}
	}
	return h.predictVector16(0, 0)
}

// colocated has the position and the partitions of the macroblock at the same position in the first picture of list 1.
type colocated struct {
	at, row       int
	types         [2]macroblockType
	preShift      int
	verticalShift int
	mixed         bool // The macroblock has fields and the current macroblock not, or the opposite.
}

// findColocated finds the macroblock at the same position in the first picture of list 1. It also changes the partition of the
// current macroblock.
func (h *coder[P]) findColocated() colocated {
	mb, f := &h.mb, h.references[1][0]
	field := toInt(mb.interlaced)
	c := colocated{at: mb.at, row: mb.y, preShift: field, verticalShift: 1}
	c.types = [2]macroblockType{f.types[c.at], f.types[c.at]}
	mb.partition = f.partitions[c.at]
	if !h.param.Interlaced || f.interlaced[c.at] == mb.interlaced {
		return c
	}
	c.mixed = true
	if mb.interlaced {
		c.row = mb.y &^ 1
		c.at = mb.x + mb.stride*c.row
		c.preShift, c.verticalShift = 0, 0
		c.types = [2]macroblockType{f.types[c.at], f.types[c.at+mb.stride]}
		first, second := f.partitions[c.at], f.partitions[c.at+mb.stride]
		mb.partition = part8x8
		if (c.types[0].intra() || first == part16x16) && (c.types[1].intra() || second == part16x16) && first != part8x8 {
			mb.partition = part16x8
		}
		return c
	}
	poc := h.output.poc + h.output.deltaPOC[0]
	parity := toInt(abs(f.poc+f.deltaPOC[0]-poc) >= abs(f.poc+f.deltaPOC[1]-poc))
	c.row = mb.y&^1 + parity
	c.at = mb.x + mb.stride*c.row
	c.preShift, c.verticalShift = 1, 2
	c.types = [2]macroblockType{f.types[c.at], f.types[c.at]}
	mb.partition = f.partitions[c.at]
	return c
}

// blockRow returns the row of 4x4 blocks in the other picture for a row of 8x8 blocks.
//
// Parameters:
//   - y: the row of the 8x8 blocks.
//   - interlaced: the current macroblock has fields.
//   - row: the row of the current macroblock.
func (c *colocated) blockRow(y int, interlaced bool, row int) int {
	switch {
	case !c.mixed:
		return 3 * y
	case interlaced:
		return 6 * y
	}
	return 2*(row&1) + y
}

// directParts calls a function for each part of the current partition until the function returns false.
//
// Parameters:
//   - part: the partition.
//   - each: gets the column and the row of the part in units of 8 pixels, and its size in units of 4 pixels.
func directParts(part partition, each func(x, y, width, height int) bool) bool {
	size := partitionSizes[part]
	width, height := blockWidths[size]/4, blockHeights[size]/4
	for y := 0; y < 4; y += height {
		for x := 0; x < 4; x += width {
			if !each(x/2, y/2, width, height) {
				return false
			}
		}
	}
	return true
}

// predictTemporal predicts the vectors of a macroblock from the vectors of the next picture. It returns false if this is not
// possible.
func (h *coder[P]) predictTemporal() bool {
	mb, f := &h.mb, h.references[1][0]
	cached := &mb.cache
	c := h.findColocated()
	field := toInt(mb.interlaced)
	at4, at8 := 16*mb.stride*c.row+4*mb.x, 4*mb.stride*c.row+2*mb.x
	setRectangle(&cached.reference[1], 0, 0, 4, 4, 0)
	return directParts(mb.partition, func(x, y, width, height int) bool {
		var reference int8
		var vectors [2]vector
		if !c.types[y].intra() {
			row := c.blockRow(y, mb.interlaced, mb.y)
			other := int(f.references[0][at8+x+row>>1*mb.stride8])
			index := int(mb.columnToList[other>>c.preShift+2]) << field
			if !c.mixed {
				index += other & field
			}
			if index < 0 {
				return false // The reference picture is not in the current list.
			}
			distance := int(mb.distances[index][0])
			v := f.vectors[0][at4+3*x+row*mb.stride4]
			vy := int(v[1]) * (1 << c.verticalShift) / 2
			x0, y0 := (distance*int(v[0])+128)>>8, (distance*vy+128)>>8
			if h.param.Threads > 1 && (y0 > mb.searchMax[1] || y0-vy > mb.searchMax[1]) {
				return false
			}
			reference = int8(index)
			vectors = [2]vector{{int16(x0), int16(y0)}, {int16(x0 - int(v[0])), int16(y0 - vy)}}
		}
		setRectangle(&cached.reference[0], 2*x, 2*y, width, height, reference)
		setRectangle(&cached.vectors[0], 2*x, 2*y, width, height, vectors[0])
		setRectangle(&cached.vectors[1], 2*x, 2*y, width, height, vectors[1])
		return true
	})
}

// predictSpatial predicts the vectors of a macroblock from its neighbors. It returns false if this is not possible.
func (h *coder[P]) predictSpatial() bool {
	mb, f := &h.mb, h.references[1][0]
	cached := &mb.cache
	var references [2]int8
	var vectors [2]vector
	for list := range 2 {
		var n neighborVectors
		n.load(cached, list, cacheStart, 4)
		if n.references[2] == -2 {
			n.useTopLeft(cached, list, cacheStart)
		}
		// The smallest reference is the best one. A negative number is not a reference.
		references[list] = int8(min(uint8(n.references[0]), uint8(n.references[1]), uint8(n.references[2])))
		if references[list] < 0 {
			references[list] = -1
		} else {
			vectors[list] = n.predict(references[list])
		}
		setRectangle(&cached.reference[list], 0, 0, 4, 4, references[list])
		setRectangle(&cached.vectors[list], 0, 0, 4, 4, vectors[list])
	}
	mbaff := h.header.mbaff
	c := h.findColocated()
	if references[0] < 0 && references[1] < 0 {
		setRectangle(&cached.reference[0], 0, 0, 4, 4, 0)
		setRectangle(&cached.reference[1], 0, 0, 4, 4, 0)
		return true
	}
	if h.param.Threads > 1 && (int(vectors[0][1]) > mb.searchMax[1] || int(vectors[1][1]) > mb.searchMax[1]) {
		return false
	}
	if vectors == [2]vector{} || !mbaff && c.types[0].intra() || references[0] != 0 && references[1] != 0 {
		return true
	}
	at4, at8 := 4*(mb.stride4*c.row+mb.x), 2*(mb.stride8*c.row+mb.x)
	return directParts(mb.partition, func(x, y, width, height int) bool {
		if mbaff && c.types[y].intra() {
			return true
		}
		// A block that does not move in the next picture also does not move in this picture.
		row := c.blockRow(y, mb.interlaced, mb.y)
		block := at8 + x + row>>1*mb.stride8
		var v vector
		switch at := at4 + 3*x + row*mb.stride4; {
		case f.references[0][block] == 0:
			v = f.vectors[0][at]
		case f.references[0][block] < 0 && f.references[1][block] == 0:
			v = f.vectors[1][at]
		default:
			return true
		}
		if abs(v[0]) <= 1 && abs(v[1]) <= 1 {
			for list, reference := range references {
				if reference == 0 {
					setRectangle(&cached.vectors[list], 2*x, 2*y, width, height, vector{})
				}
			}
		}
		return true
	})
}

// predictDirect predicts the vectors and the reference pictures of a macroblock in a B slice. It returns false if this is not
// possible.
//
// Parameters:
//   - changed: gets the information if the prediction is different from the prediction before, or nil.
func (h *coder[P]) predictDirect(changed *bool) bool {
	mb := &h.mb
	c := &mb.cache
	if h.param.Analysis.Direct == DirectNone {
		return false
	}
	available := false
	if h.header.directSpatial {
		available = h.predictSpatial()
	} else {
		available = h.predictTemporal()
	}
	if !available {
		return false
	}
	if changed != nil {
		different := func(block int) bool {
			at := cacheIndex[4*block]
			return c.directVectors[0][block] != c.vectors[0][at] || c.directVectors[1][block] != c.vectors[1][at] ||
				c.directReferences[0][block] != c.reference[0][at] || c.directReferences[1][block] != c.reference[1][at]
		}
		*changed = different(0) || mb.partition != part16x16 && different(3) ||
			mb.partition == part8x8 && (different(1) || different(2))
		if !*changed {
			return true
		}
	}
	for list := range 2 {
		for block := range 4 {
			at := cacheIndex[4*block]
			c.directVectors[list][block], c.directReferences[list][block] = c.vectors[list][at], c.reference[list][at]
		}
	}
	c.directPartition = mb.partition
	return true
}

// vectorCandidates finds vectors for the start of the search of a 16x16 block. The standard does not define them.
//
// Parameters:
//   - list, reference: the reference picture.
//   - out: gets the vectors.
//
// The result is the number of vectors.
func (h *coder[P]) vectorCandidates(list, reference int, out *[9]vector) (count int) {
	mb := &h.mb
	add := func(v vector) {
		out[count] = v
		count++
	}
	if at := cacheIndex[12]; h.header.kind == sliceB && int(mb.cache.reference[list][at]) == reference {
		add(mb.cache.vectors[list][at])
	}
	if reference == 0 && h.frames.haveLow {
		distance := h.source.index - h.references[0][0].index - 1
		if list == 1 {
			distance = h.references[1][0].index - h.source.index - 1
		}
		if distance <= h.param.BFrames {
			if low := h.source.lowVectors[list][distance]; low[0][0] != 0x7fff {
				add(vector{low[mb.at][0] * 2, low[mb.at][1] * 2})
			}
		}
	}
	for _, at := range [4]int{mb.left[0], mb.top, mb.topLeft, mb.topRight} {
		if !h.header.mbaff {
			add(mb.vectors16[list][reference][at+1])
		} else if at >= 0 {
			shift := 1 + toInt(mb.interlaced) - toInt(mb.fields[at])
			v := mb.vectors16[list][reference<<1>>shift][at+1]
			add(vector{v[0], int16(int(v[1]) * 2 >> shift)})
		}
	}
	first := h.references[0][0]
	if first.referenceCounts[0] == 0 {
		return count
	}
	field := mb.y & 1
	current := h.output.poc + h.output.deltaPOC[field]
	other := h.references[list][reference>>toInt(h.header.mbaff)].poc + first.deltaPOC[field^reference&1]
	scale := (current - other) * int(first.inversePOC[toInt(mb.interlaced)&field])
	addOther := func(at int) {
		v := first.vectors16[at+1]
		add(vector{
			int16(clip((int(v[0])*scale+128)>>8, -1<<15, 1<<15-1)), int16(clip((int(v[1])*scale+128)>>8, -1<<15, 1<<15-1)),
		})
	}
	addOther(mb.at)
	if mb.x < mb.width-1 {
		addOther(mb.at + 1)
	}
	if mb.y < mb.height-1 {
		addOther(mb.at + mb.stride)
	}
	return count
}
