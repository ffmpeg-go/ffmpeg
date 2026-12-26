// The search for motion vectors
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

// Ported to Go from encoder/me.c in x264 core 165, commit b35605ac.

package x264

import "slices"

// mostCost is larger than each cost. mostDistortion is the same for the costs with 64 bits.
const (
	mostCost       = 1 << 28
	mostDistortion = 1 << 60
)

// offset is the difference between two positions.
type offset struct{ x, y int }

// These are the positions around a vector for the searches.
var (
	// hexagon has the corners of a hexagon. Two entries are there two times, so that the next search can start at each corner.
	hexagon = [8]offset{{-1, -2}, {-2, 0}, {-1, 2}, {1, 2}, {2, 0}, {1, -2}, {-1, -2}, {-2, 0}}
	square  = [9]offset{{0, 0}, {0, -1}, {0, 1}, {-1, 0}, {1, 0}, {-1, -1}, {-1, 1}, {1, -1}, {1, 1}}

	// previousCorner has (i-1) mod 6.
	previousCorner = [8]int{5, 0, 1, 2, 3, 4, 5, 0}

	innerOctagon = []offset{{0, -2}, {-1, -1}, {1, -1}, {-2, 0}, {2, 0}, {-1, 1}, {1, 1}, {0, 2}}
	outerOctagon = []offset{{-1, -2}, {1, -2}, {-2, -1}, {2, -1}, {-2, 1}, {2, 1}, {-1, 2}, {1, 2}}
	corners      = []offset{{-2, -2}, {-2, 2}, {2, -2}, {2, 2}}
	largeHexagon = []offset{
		{0, -4}, {0, 4}, {-2, -3}, {2, -3}, {-4, -2}, {4, -2}, {-4, -1}, {4, -1},
		{-4, 0}, {4, 0}, {-4, 1}, {4, 1}, {-4, 2}, {4, 2}, {-2, 3}, {2, 3},
	}
)

// diamond returns the four positions next to a vector.
func diamond() []offset { return square[1:5] }

// subpixelSteps has the number of steps for the search between the pixels, for each quality.
var subpixelSteps = [12]struct {
	finalHalf, finalQuarter int // The steps for the selected type.
	half, quarter           int // The steps for all types.
}{
	{0, 0, 0, 0}, {1, 1, 0, 0}, {0, 1, 1, 0}, {0, 2, 1, 0}, {0, 2, 1, 1}, {0, 2, 1, 2}, {0, 0, 2, 2}, {0, 0, 2, 2},
	{0, 0, 4, 10}, {0, 0, 4, 10}, {0, 0, 4, 10}, {0, 0, 4, 10},
}

// motion is a search for the vector of a block.
type motion[P sample] struct {
	size          blockSize
	costs         []uint16 // The costs of the components of a vector. The middle is for the value zero.
	referenceCost int
	index         int // The index of the reference picture.
	weights       *[3]weight
	references    *[3]reference[P]
	whole         *wholeReference[P] // The reference with the weight.
	x, y          int                // The position of the block in the macroblock.
	sourceAt      [3]int             // The position of the block in the copies of the source.
	sums          []uint16           // The sums of blocks in the reference picture.
	sumsAt        int                // The position of the sums of the blocks with 8x8 pixels.
	sumsSmall     int                // The distance to the sums of the blocks with 4x4 pixels.

	predicted  vector
	vectorCost int
	cost       int
	vector     vector
}

// costOf returns the cost of a vector.
//
// Parameters:
//   - x, y: the vector.
func (m *motion[P]) costOf(x, y int) int {
	middle := len(m.costs) / 2
	return int(m.costs[middle+x-int(m.predicted[0])]) + int(m.costs[middle+y-int(m.predicted[1])])
}

// wholeSearch is a search for a vector in units of one pixel.
type wholeSearch[P sample] struct {
	*motion[P]
	compare    compareFunc[P]
	source     []P
	pix        []P
	at, stride int
	minX, maxX int
	minY, maxY int
	x, y, cost int // The best vector and its cost.
}

// measure returns the cost of a vector.
//
// Parameters:
//   - x, y: the vector.
func (s *wholeSearch[P]) measure(x, y int) int { return s.difference(x, y) + s.costOf(4*x, 4*y) }

// difference returns the difference between the source and the block for a vector.
//
// Parameters:
//   - x, y: the vector.
func (s *wholeSearch[P]) difference(x, y int) int {
	return s.compare(s.source, sourceStride, s.pix[s.at+y*s.stride+x:], s.stride)
}

// try measures a vector. It tells if the vector is the best one.
//
// Parameters:
//   - x, y: the vector.
func (s *wholeSearch[P]) try(x, y int) bool {
	if cost := s.measure(x, y); cost < s.cost {
		s.x, s.y, s.cost = x, y, cost
		return true
	}
	return false
}

// around measures vectors around a center. It returns the index of the best one, or -1 if no vector is better.
//
// Parameters:
//   - x, y: the center.
//   - list: the vectors relative to the center.
func (s *wholeSearch[P]) around(x, y int, list []offset) int {
	best := -1
	for i, o := range list {
		if s.try(x+o.x, y+o.y) {
			best = i
		}
	}
	return best
}

// inRange tells if the best vector is in the limits.
func (s *wholeSearch[P]) inRange() bool {
	return s.x >= s.minX && s.x <= s.maxX && s.y >= s.minY && s.y <= s.maxY
}

// searchDiamond moves to the best neighbor until no neighbor is better.
//
// Parameters:
//   - size: the largest number of steps.
func (s *wholeSearch[P]) searchDiamond(size int) {
	for range size {
		if s.around(s.x, s.y, diamond()) < 0 || !s.inRange() {
			return
		}
	}
}

// searchHexagon moves to the best corner of a hexagon until no corner is better. Then it measures the eight neighbors.
//
// Parameters:
//   - size: the size of the search.
func (s *wholeSearch[P]) searchHexagon(size int) {
	if direction := s.around(s.x, s.y, hexagon[1:7]); direction >= 0 {
		// The other three corners of the next hexagon are not new.
		for i := size>>1 - 1; i > 0 && s.inRange(); i-- {
			step := s.around(s.x, s.y, hexagon[direction:direction+3])
			if step < 0 {
				break
			}
			direction = previousCorner[direction+step]
		}
	}
	s.around(s.x, s.y, square[1:])
}

// cross measures vectors on a horizontal line and on a vertical line.
//
// Parameters:
//   - x, y: the center.
//   - start: the first distance.
//   - sizeX, sizeY: the limits for the distance.
func (s *wholeSearch[P]) cross(x, y, start, sizeX, sizeY int) {
	for i := start; i < sizeX; i += 2 {
		if x+i <= s.maxX {
			s.try(x+i, y)
		}
		if x-i >= s.minX {
			s.try(x-i, y)
		}
	}
	for i := start; i < sizeY; i += 2 {
		if y+i <= s.maxY {
			s.try(x, y+i)
		}
		if y-i >= s.minY {
			s.try(x, y-i)
		}
	}
}

// rangeFactors has the factors for the size of the search, in quarters. The indexes show how different the candidates are, and
// how large the cost is.
var rangeFactors = [4][4]int{{3, 3, 4, 4}, {3, 4, 4, 4}, {4, 4, 4, 5}, {4, 4, 5, 6}}

// adaptRange returns the size of the search for a block.
//
// Parameters:
//   - size: the size that the program selected.
//   - candidates: the vectors of the neighbors.
//   - shift: the difference between the size of a macroblock and the size of the block, in bits.
func (s *wholeSearch[P]) adaptRange(size int, candidates []vector, shift int) int {
	if len(candidates) == 0 {
		return size
	}
	distance := func(a, b vector) int { return abs(int(a[0])-int(b[0])) + abs(int(a[1])-int(b[1])) }
	difference, count := 25, 1
	if s.size != size16x16 {
		difference = distance(s.predicted, candidates[0])
	}
	if len(candidates) > 1 {
		count = len(candidates) - 1
		if s.size == size16x16 {
			difference = 0 // The candidates already include the vectors for the prediction.
		} else {
			count++
		}
		for i, v := range candidates[1:] {
			difference += distance(candidates[i], v)
		}
	}
	near, small := 0, 0
	for near < 3 && difference >= 10<<near*count {
		near++
	}
	for small < 3 && s.cost >= 1000<<small>>shift {
		small++
	}
	return size * rangeFactors[near][small] >> 2
}

// searchUneven searches with a cross and with large hexagons.
//
// Parameters:
//   - size: the size of the search.
//   - x, y: the predicted vector.
//   - candidates: the vectors of the neighbors.
func (s *wholeSearch[P]) searchUneven(size, x, y int, candidates []vector) {
	shift := [7]int{0, 1, 1, 2, 3, 3, 4}[s.size]
	first := s.cost
	s.around(x, y, diamond())
	if x|y != 0 {
		s.around(0, 0, diamond())
	}
	if s.size == size4x4 {
		s.searchHexagon(size)
		return
	}
	second := s.cost
	if s.x|s.y != 0 && (s.x-x)|(s.y-y) != 0 {
		s.around(s.x, s.y, diamond())
	}
	start := 1
	if s.cost == second {
		start = 3
	}

	centerX, centerY := s.x, s.y
	if s.cost == second && s.cost < 2000>>shift {
		s.around(centerX, centerY, innerOctagon)
		if s.cost == first && s.cost < 500>>shift {
			return
		}
		if s.cost == second {
			short := size>>1 | 1
			s.cross(centerX, centerY, 3, short, short)
			s.around(centerX, centerY, outerOctagon)
			if s.cost == second {
				return
			}
			start = short + 2
		}
	}

	size = s.adaptRange(size, candidates, shift)
	s.cross(centerX, centerY, start, size, size>>1)
	s.around(centerX, centerY, corners)
	centerX, centerY = s.x, s.y
	for i := 1; i <= max(size>>2, 1); i++ {
		for _, o := range largeHexagon {
			vx, vy := centerX+o.x*i, centerY+o.y*i
			if vx >= s.minX && vx <= s.maxX && vy >= s.minY && vy <= s.maxY {
				s.try(vx, vy)
			}
		}
	}
	if s.inRange() {
		s.searchHexagon(size)
	}
}

// match is a vector with its cost.
type match struct{ cost, x, y int }

// exhaustiveSearch has the data for the search of all vectors in a range.
type exhaustiveSearch[P sample] struct {
	*wholeSearch[P]
	left, right, top, bottom int
	parts                    []int  // The sums of the parts of the source.
	partsAt                  [4]int // The offsets of the parts in the sums of the reference picture.
	sumsAt                   int
	found                    []int16
	horizontal               []uint16 // The costs of the horizontal components. The first entry is for the vector zero.
	middle                   int      // The index of the entry for the vector zero.
}

// newExhaustiveSearch prepares the search around the best vector.
//
// Parameters:
//   - s: the search.
//   - size: the size of the range.
//   - buffer: memory for the sums.
func (h *coder[P]) newExhaustiveSearch(s *wholeSearch[P], size int, buffer *[4]int) *exhaustiveSearch[P] {
	e := &exhaustiveSearch[P]{
		wholeSearch: s, sumsAt: s.sumsAt, left: max(s.x-size, s.minX), right: min(s.x+size, s.maxX),
		top: max(s.y-size, s.minY), bottom: min(s.y+size, s.maxY),
	}
	part := size8x8
	if s.size > size8x8 {
		part = size4x4
		e.sumsAt += s.sumsSmall
	}
	distance := blockWidths[part]
	sum := func(at int) int { total, _ := h.k.sums[size8x8](s.source[at:], sourceStride); return int(total) }
	if part == size4x4 {
		sum = func(at int) (total int) {
			for y := range 4 {
				for _, v := range s.source[at+y*sourceStride:][:4] {
					total += int(v)
				}
			}
			return total
		}
	}
	add := func(x, y int) {
		e.partsAt[len(e.parts)] = x + y*s.stride
		e.parts = append(e.parts, sum(x+y*sourceStride))
	}
	e.parts = buffer[:0]
	add(0, 0)
	switch s.size {
	case size16x16:
		// The order is the order of the comparison. It has no effect on the result.
		add(distance, 0)
		add(0, distance)
		add(distance, distance)
	case size16x8, size8x4:
		add(distance, 0)
	case size8x16, size4x8:
		add(0, distance)
	}

	width := (e.right - e.left + 4) &^ 3
	h.scratch.found = slices.Grow(h.scratch.found[:0], width)[:width]
	e.found = h.scratch.found
	predicted := -int(s.predicted[0])
	e.horizontal = h.costs.wholeVectors[h.mb.quantizer][predicted&3]
	e.middle = len(e.horizontal)/2 + predicted>>2
	return e
}

// row finds the vectors of a row that can have a small cost.
//
// Parameters:
//   - y: the row.
//   - limit: the limit for the cost.
func (e *exhaustiveSearch[P]) row(y, limit int) []int16 {
	costs := e.horizontal[e.middle+e.left:]
	count := eliminate(e.parts, e.sums[e.sumsAt+y*e.stride+e.left:], &e.partsAt, costs, e.found, len(e.found), limit)
	return e.found[:count]
}

// searchAll measures all vectors in a range.
//
// Parameters:
//   - s: the search.
//   - size: the size of the range.
func (h *coder[P]) searchAll(s *wholeSearch[P], size int) {
	var buffer [4]int
	e := h.newExhaustiveSearch(s, size, &buffer)
	for y := e.top; y <= e.bottom; y++ {
		vertical := s.vertical(y)
		if s.cost <= vertical {
			continue
		}
		for _, x := range e.row(y, s.cost-vertical) {
			s.try(e.left+int(x), y)
		}
	}
}

// vertical returns the cost of the vertical component of a vector.
//
// Parameters:
//   - y: the component in pixels.
func (s *wholeSearch[P]) vertical(y int) int {
	return int(s.costs[len(s.costs)/2+4*y-int(s.predicted[1])])
}

// searchTransformed measures all vectors in a range with the sum of the absolute differences. Then it measures the best ones
// with the SATD.
//
// Parameters:
//   - s: the search.
//   - size: the size of the range.
func (h *coder[P]) searchTransformed(s *wholeSearch[P], size int) {
	var buffer [4]int
	e := h.newExhaustiveSearch(s, size, &buffer)
	compare := h.k.sad[s.size]
	absolute := func(x, y int) int { return compare(s.source, sourceStride, s.pix[s.at+y*s.stride+x:], s.stride) }

	factor := 12
	if size <= 16 {
		factor = 10
	} else if size <= 24 {
		factor = 11
	}
	best := absolute(s.x, s.y) + s.costOf(4*s.x, 4*s.y)
	list := h.scratch.matches[:0]
	for y := e.top; y <= e.bottom; y++ {
		vertical := s.vertical(y)
		if best <= vertical {
			continue
		}
		best -= vertical
		for _, x := range e.row(y, best*17>>4) {
			// The cost of x is not relative to the start of the range. The reference encoder does the same.
			cost := absolute(e.left+int(x), y) + int(e.horizontal[e.middle+int(x)])
			if cost < best*factor>>3 {
				best = min(best, cost)
				list = append(list, match{cost: cost + vertical, x: e.left + int(x), y: y})
			}
		}
		best += vertical
	}
	h.scratch.matches = list

	most := size >> 1
	for threshold := best * factor >> 3; len(list) > 2*most && threshold > best; {
		threshold = (threshold + best) >> 1
		list = slices.DeleteFunc(list, func(m match) bool { return m.cost > threshold })
	}
	for len(list) > most {
		worst := 0
		for i, m := range list {
			if m.cost > list[worst].cost {
				worst = i
			}
		}
		list[worst] = list[len(list)-1]
		list = list[:len(list)-1]
	}
	for _, m := range list {
		s.try(m.x, m.y)
	}
}

// clipCandidates selects the candidates that are different from zero and from the predicted vector, and moves them into the
// limits of the search.
//
// Parameters:
//   - dst: gets the candidates.
//   - candidates: the vectors.
//   - predicted: the predicted vector.
//   - whole: change the vectors to units of one pixel.
func (h *coder[P]) clipCandidates(dst *[16]vector, candidates []vector, predicted vector, whole bool) []vector {
	list := dst[:0]
	scale := pick(whole, 1, 4)
	least, most := &h.mb.wholeMin, &h.mb.wholeMax
	for _, v := range candidates {
		if whole {
			v = vector{(v[0] + 2) >> 2, (v[1] + 2) >> 2}
		}
		if v == (vector{}) || v == predicted {
			continue
		}
		list = append(list, vector{
			int16(min(max(int(v[0]), least[0]*scale), most[0]*scale)), int16(min(max(int(v[1]), least[1]*scale), most[1]*scale)),
		})
	}
	return list
}

// search finds the vector of a block.
//
// Parameters:
//   - m: the search. It gets the result.
//   - candidates: other vectors that are possibly good.
//   - threshold: the function stops early if the cost is much larger than this value. It gets the smallest cost. It can be nil.
func (h *coder[P]) search(m *motion[P], candidates []vector, threshold *int) {
	mb := &h.mb
	s := &wholeSearch[P]{
		motion: m, compare: h.compareWhole[m.size], source: mb.source(0, m.sourceAt[0]), pix: m.whole.pix,
		at: m.whole.at + m.y*m.references[0].stride + m.x, stride: m.references[0].stride,
		minX: mb.wholeMin[0], maxX: mb.wholeMax[0], minY: mb.wholeMin[1], maxY: mb.wholeMax[1],
	}
	var buffer [16]vector
	var predicted, best vector // The limited prediction, and the best candidate between the pixels.
	var centerX, centerY int
	bestCost := mostCost
	s.cost = mostCost
	precise := mb.subpixel >= 3
	if precise {
		var block [16 * 16]P
		measure := func(v vector) int { return h.measureVector(m, block[:], int(v[0]), int(v[1])) }
		predicted = vector{
			int16(min(max(int(m.predicted[0]), 4*s.minX), 4*s.maxX)), int16(min(max(int(m.predicted[1]), 4*s.minY), 4*s.maxY)),
		}
		centerX, centerY = (int(predicted[0])+2)>>2, (int(predicted[1])+2)>>2
		predictedCost := measure(predicted)
		best, bestCost = predicted, predictedCost
		for _, v := range h.clipCandidates(&buffer, candidates, predicted, false) {
			if cost := measure(v); cost < bestCost {
				best, bestCost = v, cost
			}
		}
		s.x, s.y = (int(best[0])+2)>>2, (int(best[1])+2)>>2
		if (best[0]|best[1])&3 != 0 {
			s.try(s.x, s.y)
		} else {
			s.cost = bestCost
		}
		if predicted != (vector{}) {
			if s.x|s.y != 0 {
				s.try(0, 0)
			}
		} else if predictedCost < s.cost {
			s.x, s.y, s.cost = 0, 0, predictedCost
		}
	} else {
		centerX = min(max((int(m.predicted[0])+2)>>2, s.minX), s.maxX)
		centerY = min(max((int(m.predicted[1])+2)>>2, s.minY), s.maxY)
		predicted = vector{int16(centerX), int16(centerY)}
		// The search between the pixels often finds the predicted vector, thus the rounded vector has no cost here.
		s.x, s.y, s.cost = centerX, centerY, s.difference(centerX, centerY)
		for _, v := range h.clipCandidates(&buffer, candidates, predicted, true) {
			s.try(int(v[0]), int(v[1]))
		}
		if predicted != (vector{}) {
			s.try(0, 0)
		}
	}

	switch size := h.param.Analysis.MotionRange; mb.motion {
	case MotionDiamond:
		s.searchDiamond(size)
	case MotionHexagon:
		s.searchHexagon(size)
	case MotionMultiHexagon:
		s.searchUneven(size, centerX, centerY, candidates)
	case MotionExhaustive:
		h.searchAll(s, size)
	default:
		h.searchTransformed(s, size)
	}

	m.vector, m.cost = vector{int16(4 * s.x), int16(4 * s.y)}, s.cost
	if !precise {
		m.vectorCost = m.costOf(4*s.x, 4*s.y)
		if s.x == centerX && s.y == centerY {
			m.cost += m.vectorCost
		}
	} else if bestCost < s.cost {
		m.vector, m.cost = best, bestCost
	}
	if mb.subpixel >= 2 {
		steps := &subpixelSteps[mb.subpixel]
		h.refineSubpixel(m, steps.half, steps.quarter, threshold, false)
	}
}

// measureVector returns the cost of a vector with the comparison for complete pixels.
//
// Parameters:
//   - m: the search.
//   - buffer: memory for a block.
//   - x, y: the vector.
func (h *coder[P]) measureVector(m *motion[P], buffer []P, x, y int) int {
	pix, stride := h.k.getLuma(
		buffer, 16, &m.references[0], x+4*m.x, y+4*m.y, blockWidths[m.size], blockHeights[m.size], &m.weights[0],
	)
	return h.compareWhole[m.size](h.mb.source(0, m.sourceAt[0]), sourceStride, pix, stride) + m.costOf(x, y)
}

// refine improves the vector of the selected type.
//
// Parameters:
//   - m: the search.
func (h *coder[P]) refine(m *motion[P]) {
	if m.size <= size8x8 {
		m.cost -= m.referenceCost
	}
	steps := &subpixelSteps[h.mb.subpixel]
	h.refineSubpixel(m, steps.finalHalf, steps.finalQuarter, nil, true)
}

// refineDuplicate improves a vector for a reference picture that is a copy of a different one.
//
// Parameters:
//   - m: the search.
//   - threshold: refer to [coder.search].
func (h *coder[P]) refineDuplicate(m *motion[P], threshold *int) {
	h.refineSubpixel(m, 0, min(2, subpixelSteps[h.mb.subpixel].quarter), threshold, false)
}

// subpixelSearch is a search for a vector between the pixels.
type subpixelSearch[P sample] struct {
	*motion[P]
	h      *coder[P]
	chroma bool // Compare the chroma also.
	final  bool // This is the last search for the block.
	x, y   int  // The best vector.
	cost   int

	// The directions of the best vector and of the last step. The search does not go back to the vector before.
	direction, last int
}

// try measures a vector with the comparison for the decisions.
//
// Parameters:
//   - x, y: the vector.
//   - direction: the direction of the step, or -1. An even direction and the next one are opposite.
func (s *subpixelSearch[P]) try(x, y, direction int) {
	if !s.final && direction^1 == s.last {
		return
	}
	h, m := s.h, s.motion
	width, height := blockWidths[m.size], blockHeights[m.size]
	compare := h.compare[m.size]
	var buffer [16 * 16]P
	blockX, blockY := x+4*m.x, y+4*m.y
	measure := func(plane int) int {
		pix, stride := h.k.getLuma(buffer[:], 16, &m.references[plane], blockX, blockY, width, height, &m.weights[plane])
		return compare(h.mb.source(plane, m.sourceAt[plane]), sourceStride, pix, stride)
	}
	cost := measure(0) + m.costOf(x, y)
	if s.chroma && cost < s.cost {
		if h.chromaFormat() == chroma444 {
			if cost += measure(1); cost < s.cost {
				cost += measure(2)
			}
		} else {
			rows := height >> h.chromaShiftY
			h.moveChroma(buffer[:], buffer[8:], 16, &m.references[1], m.index, blockX, blockY, width/2, rows)
			for plane := 1; plane < 3 && cost < s.cost; plane++ {
				pix := buffer[8*(plane-1):]
				if w := &m.weights[plane]; w.active {
					h.k.weigh(pix, 16, pix, 16, w, width/2, rows)
				}
				cost += h.compare[h.chromaSizes[m.size]](h.mb.source(plane, m.sourceAt[plane]), sourceStride, pix, 16)
			}
		}
	}
	if cost < s.cost {
		s.x, s.y, s.cost, s.direction = x, y, cost, direction
	}
}

// inside tells if the best vector is in the limits, with some space around it.
func (s *subpixelSearch[P]) inside() bool {
	mb := &s.h.mb
	return s.y > mb.searchMin[1] && s.y < mb.searchMax[1] && s.x > mb.searchMin[0] && s.x < mb.searchMax[0]
}

// refineSubpixel improves a vector with half pixels and quarters of a pixel.
//
// Parameters:
//   - m: the search.
//   - half, quarter: the number of steps.
//   - threshold: refer to [coder.search].
//   - final: this is the last search for the block.
func (h *coder[P]) refineSubpixel(m *motion[P], half, quarter int, threshold *int, final bool) {
	mb := &h.mb
	s := &subpixelSearch[P]{
		motion: m, h: h, final: final, x: int(m.vector[0]), y: int(m.vector[1]), cost: m.cost, direction: -1, last: -1,
		chroma: mb.chromaMotion && (m.size <= size8x8 || h.chromaFormat() == chroma444),
	}
	var buffer [16 * 16]P
	tryWhole := func(x, y int) bool {
		if cost := h.measureVector(m, buffer[:], x, y); cost < s.cost {
			s.x, s.y, s.cost = x, y, cost
			return true
		}
		return false
	}
	if half > 0 {
		if mb.subpixel < 3 {
			x := min(max(int(m.predicted[0]), mb.searchMin[0]+2), mb.searchMax[0]-2)
			y := min(max(int(m.predicted[1]), mb.searchMin[1]+2), mb.searchMax[1]-2)
			if x != s.x || y != s.y {
				tryWhole(x, y)
			}
		}
		for range half {
			x, y, better := s.x, s.y, false
			for _, o := range diamond() {
				better = tryWhole(x+2*o.x, y+2*o.y) || better
			}
			if !better {
				break
			}
		}
	}
	if !final && (h.compareSATD || s.chroma) {
		s.cost = mostCost
		s.try(s.x, s.y, -1)
	}

	if threshold != nil {
		if s.cost*7>>3 > *threshold {
			m.cost, m.vector = s.cost, vector{int16(s.x), int16(s.y)}
			return
		}
		*threshold = min(*threshold, s.cost)
	}

	if mb.subpixel != 1 {
		s.direction = -1
		for range quarter {
			if !s.inside() {
				break
			}
			s.last = s.direction
			x, y := s.x, s.y
			for i, o := range diamond() {
				s.try(x+o.x, y+o.y, i)
			}
			if s.x == x && s.y == y {
				break
			}
		}
	} else if s.inside() {
		x, y := s.x, s.y
		for _, o := range diamond() {
			tryWhole(x+o.x, y+o.y)
		}
	}
	m.cost, m.vector = s.cost, vector{int16(s.x), int16(s.y)}
	m.vectorCost = m.costOf(s.x, s.y)
}
