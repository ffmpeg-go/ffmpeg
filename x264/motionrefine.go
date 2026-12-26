// The search for motion vectors with the real cost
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

import "math"

// pairBuffers has the predictions around two vectors for the search in both lists. The indexes are the plane, the list, and the
// position around the vector.
type pairBuffers[P sample] struct {
	blocks [3][2][9][16 * 16]P
}

// block is a block of samples.
type block[P sample] struct {
	pix    []P
	stride int
}

// pairOffsets has the changes of two vectors that change a maximum of two components.
var pairOffsets = [33][2]offset{
	{},
	{{}, {0, 1}}, {{}, {0, -1}}, {{}, {1, 0}}, {{}, {-1, 0}},
	{{0, 1}, {}}, {{0, -1}, {}}, {{1, 0}, {}}, {{-1, 0}, {}},
	{{}, {1, 1}}, {{}, {-1, -1}}, {{0, 1}, {1, 0}}, {{0, -1}, {-1, 0}},
	{{1, 1}, {}}, {{-1, -1}, {}}, {{1, 0}, {0, 1}}, {{-1, 0}, {0, -1}},
	{{0, 1}, {0, 1}}, {{0, -1}, {0, -1}}, {{1, 0}, {1, 0}}, {{-1, 0}, {-1, 0}},
	{{}, {-1, 1}}, {{}, {1, -1}}, {{0, -1}, {1, 0}}, {{0, 1}, {-1, 0}},
	{{-1, 1}, {}}, {{1, -1}, {}}, {{1, 0}, {0, -1}}, {{-1, 0}, {0, 1}},
	{{0, -1}, {0, 1}}, {{0, 1}, {0, -1}}, {{-1, 0}, {1, 0}}, {{1, 0}, {-1, 0}},
}

// nearlyEqual returns the largest cost that a more exact comparison must measure.
//
// Parameters:
//   - cost: the smallest cost.
func nearlyEqual(cost int) int { return cost + cost>>4 }

// refinePair improves the vectors of a block that uses both lists.
//
// Parameters:
//   - pair: the searches for the two lists.
//   - weightA: the weight of the first list.
//   - index: the index of the block of 8x8 pixels.
//   - lambda: the cost of a bit in units of the squared error. If it is zero, the function does not calculate the real cost.
func (h *coder[P]) refinePair(pair [2]*motion[P], weightA, index, lambda int) {
	mb := &h.mb
	exact := lambda != 0
	size := pair[0].size
	width, height := blockWidths[size], blockHeights[size]
	x, y := index&1, index>>1
	var vectors [2]offset
	for list, m := range pair {
		vectors[list] = offset{int(m.vector[0]), int(m.vector[1])}
		if v := vectors[list]; v.y < mb.searchMin[1]+8 || v.y > mb.searchMax[1]-8 || v.x < mb.searchMin[0]+8 ||
			v.x > mb.searchMax[0]-8 {
			return
		}
	}
	if exact {
		// This function does the prediction of the samples.
		mb.skipMotion = true
		defer func() { mb.skipMotion = false }()
		if size != size16x16 && index != 0 {
			for list, m := range pair {
				m.predicted = h.predictVector(list, 4*index, width/4)
			}
		}
	}
	if h.pairs == nil {
		h.pairs = &pairBuffers[P]{}
	}
	planeCount := pick(exact, h.lumaPlanes(), 1)
	small := exact && h.hasSmallChroma()
	var blocks [3][2][9]block[P]
	load := func(list int) {
		m := pair[list]
		for _, o := range square {
			i := 4 + 3*o.x + o.y
			vx, vy := vectors[list].x+o.x+4*m.x, vectors[list].y+o.y+4*m.y
			for plane := range planeCount {
				b := &blocks[plane][list][i]
				b.pix, b.stride = h.k.getLuma(
					h.pairs.blocks[plane][list][i][:], 16, &m.references[plane], vx, vy, width, height, &noWeight,
				)
			}
			if small {
				blue, red := h.pairs.blocks[1][list][i][:], h.pairs.blocks[2][list][i][:]
				h.moveChroma(blue, red, 16, &m.references[1], m.index, vx, vy, width/2, height>>h.chromaShiftY)
				blocks[1][list][i], blocks[2][list][i] = block[P]{blue, 16}, block[P]{red, 16}
			}
		}
	}
	mean := func(plane, output int, size blockSize, a, b int) {
		first, second := &blocks[plane][0][a], &blocks[plane][1][b]
		h.k.average(mb.output(plane, output), outputStride, first.pix, first.stride, second.pix, second.stride, size, weightA)
	}

	at := 8*x + 8*y*outputStride
	chromaAt := 4*x + 8>>h.chromaShiftY*y*outputStride
	cacheAt := cacheStart + 2*x + 16*y
	bestCost, bestExact := mostCost, uint64(mostDistortion)
	// Each byte has a bit for eight vertical components of the second list.
	var visited [8][8][8]uint8
	changed := [2]bool{true, true}
	for pass := range 8 {
		for list, v := range changed {
			if v {
				load(list)
			}
		}
		best := 0
		for j := toInt(pass > 0); j < len(pairOffsets); j++ {
			o := &pairOffsets[j]
			a := offset{vectors[0].x + o[0].x, vectors[0].y + o[0].y}
			b := offset{vectors[1].x + o[1].x, vectors[1].y + o[1].y}
			seen, bit := &visited[a.x&7][a.y&7][b.x&7], uint8(1)<<(b.y&7)
			if pass > 0 && *seen&bit != 0 {
				continue
			}
			*seen |= bit
			i0, i1 := 4+3*o[0].x+o[0].y, 4+3*o[1].x+o[1].y
			mean(0, at, size, i0, i1)
			cost := h.compare[size](mb.source(0, pair[0].sourceAt[0]), sourceStride, mb.output(0, at), outputStride) +
				pair[0].costOf(a.x, a.y) + pair[1].costOf(b.x, b.y)
			if !exact {
				if cost < bestCost {
					bestCost, best = cost, j
				}
				continue
			}
			if cost >= nearlyEqual(bestCost) {
				continue
			}
			bestCost = min(bestCost, cost)
			mb.cache.vectors[0][cacheAt] = vector{int16(a.x), int16(a.y)}
			mb.cache.vectors[1][cacheAt] = vector{int16(b.x), int16(b.y)}
			for plane := 1; plane < 3; plane++ {
				if small {
					mean(plane, chromaAt, h.chromaSizes[size], i0, i1)
				} else if planeCount == 3 {
					mean(plane, at, size, i0, i1)
				}
			}
			if v := h.partCost(lambda, 4*index, size); v < bestExact {
				bestExact, best = v, j
			}
		}
		if best == 0 {
			break
		}
		for list, o := range pairOffsets[best] {
			vectors[list].x += o.x
			vectors[list].y += o.y
			changed[list] = o != offset{}
		}
	}
	for list, m := range pair {
		m.vector = vector{int16(vectors[list].x), int16(vectors[list].y)}
		if exact {
			h.cacheVector(list, 2*x, 2*y, width/4, height/4, m, 33)
		}
	}
}

// cacheVector stores the vector of a block and its difference from the prediction.
//
// Parameters:
//   - list: the list.
//   - x, y, width, height: the block in units of four pixels.
//   - m: the search for the block.
//   - most: the largest difference to store.
func (h *coder[P]) cacheVector(list, x, y, width, height int, m *motion[P], most int) {
	setRectangle(&h.mb.cache.vectors[list], x, y, width, height, m.vector)
	setRectangle(&h.mb.cache.differences[list], x, y, width, height, [2]uint8{
		uint8(min(abs(int(m.vector[0])-int(m.predicted[0])), most)), uint8(min(abs(int(m.vector[1])-int(m.predicted[1])), most)),
	})
}

// exactSearch is a search for a vector with the real cost of the block.
type exactSearch[P sample] struct {
	*motion[P]
	h          *coder[P]
	lambda     int
	index      int // The first block of 4x4 pixels.
	cached     *vector
	output     int // The position of the block in the output.
	chroma     int // The same for the chroma.
	bestSATD   int
	x, y       int // The best vector.
	best       uint64
	direction  int
	avoid      offset // The search does not measure this vector.
	columns    int
	rows       int
	pairChroma bool
}

// measure returns the cost of a vector with the comparison for the decisions, and writes the prediction to the output.
//
// Parameters:
//   - x, y: the vector.
func (s *exactSearch[P]) measure(x, y int) int {
	h, m := s.h, s.motion
	output := h.mb.output(0, s.output)
	h.k.moveLuma(output, outputStride, &m.references[0], x+4*m.x, y+4*m.y, s.columns, s.rows, &m.weights[0])
	cost := h.compare[m.size](h.mb.source(0, m.sourceAt[0]), sourceStride, output, outputStride) + m.costOf(x, y)
	s.bestSATD = min(s.bestSATD, cost)
	return cost
}

// try calculates the real cost of a vector if its cost is small.
//
// Parameters:
//   - x, y: the vector.
//   - cost: the result of [exactSearch.measure].
//   - direction: the direction of the step.
func (s *exactSearch[P]) try(x, y, cost, direction int) {
	if cost > nearlyEqual(s.bestSATD) {
		return
	}
	h, m := s.h, s.motion
	*s.cached = vector{int16(x), int16(y)}
	vx, vy := x+4*m.x, y+4*m.y
	if h.chromaFormat() == chroma444 {
		for plane := 1; plane < 3; plane++ {
			h.k.moveLuma(
				h.mb.output(plane, s.output), outputStride, &m.references[plane], vx, vy, s.columns, s.rows, &m.weights[plane],
			)
		}
	} else if s.pairChroma {
		rows := s.rows >> h.chromaShiftY
		h.moveChroma(
			h.mb.output(1, s.chroma), h.mb.output(2, s.chroma), outputStride, &m.references[1], m.index, vx, vy, s.columns/2, rows,
		)
		for plane := 1; plane < 3; plane++ {
			if w := &m.weights[plane]; w.active {
				pix := h.mb.output(plane, s.chroma)
				h.k.weigh(pix, outputStride, pix, outputStride, w, s.columns/2, rows)
			}
		}
	}
	if v := h.partCost(s.lambda, s.index, m.size); v < s.best {
		s.best, s.x, s.y, s.direction = v, x, y, direction
	}
}

// around measures vectors around the best vector. It returns the index of the best one, or -1.
//
// Parameters:
//   - list: the vectors relative to the center.
func (s *exactSearch[P]) around(list []offset) int {
	s.direction = -1
	x, y := s.x, s.y
	for i, o := range list {
		vx, vy := x+o.x, y+o.y
		cost := mostCost
		if (offset{vx, vy}) != s.avoid {
			cost = s.measure(vx, vy)
		}
		s.try(vx, vy, cost, i)
	}
	return s.direction
}

// refineExact improves a vector with the real cost of the block.
//
// Parameters:
//   - m: the search.
//   - lambda: the cost of a bit in units of the squared error.
//   - index: the first block of 4x4 pixels.
//   - list: the list.
func (h *coder[P]) refineExact(m *motion[P], lambda, index, list int) {
	mb := &h.mb
	part := index >> 2
	s := &exactSearch[P]{
		motion: m, h: h, lambda: lambda, index: index, cached: &mb.cache.vectors[list][cacheIndex[index]],
		output: outputOffset[index], chroma: part>>1*(8*outputStride>>h.chromaShiftY) + part&1*4,
		x: int(m.vector[0]), y: int(m.vector[1]), best: mostDistortion, bestSATD: math.MaxInt,
		columns: blockWidths[m.size], rows: blockHeights[m.size], pairChroma: h.hasSmallChroma() && m.size <= size8x8,
	}
	mb.skipMotion = true
	defer func() { mb.skipMotion = false }()
	if m.size != size16x16 && index != 0 {
		m.predicted = h.predictVector(list, index, s.columns/4)
	}
	predicted := offset{int(m.predicted[0]), int(m.predicted[1])}
	s.avoid = predicted
	s.measure(s.x, s.y)
	if m.size != size16x16 {
		s.try(s.x, s.y, 0, 0)
	} else {
		s.best = uint64(m.cost)
	}
	if (offset{s.x, s.y}) != predicted && predicted.x >= mb.searchMin[0] && predicted.x <= mb.searchMax[0] &&
		predicted.y >= mb.searchMin[1] && predicted.y <= mb.searchMax[1] {
		s.try(predicted.x, predicted.y, s.measure(predicted.x, predicted.y), 0)
		if (offset{s.x, s.y}) == predicted {
			s.avoid = offset{int(m.vector[0]), int(m.vector[1])}
		}
	}
	if s.y < mb.searchMin[1]+3 || s.y > mb.searchMax[1]-3 || s.x < mb.searchMin[0]+3 || s.x > mb.searchMax[0]-3 {
		return
	}

	if direction := s.around(hexagon[1:7]); direction >= 0 {
		for range 9 {
			if s.y < mb.searchMin[1]+3 || s.y > mb.searchMax[1]-3 {
				break
			}
			first := previousCorner[direction+1]
			step := s.around(hexagon[first : first+3])
			if step < 0 {
				break
			}
			direction = first - 1 + step
		}
	}
	s.around(square[1:])
	m.cost, m.vector = int(s.best), vector{int16(s.x), int16(s.y)}
	h.cacheVector(list, blockX[index], blockY[index], s.columns/4, s.rows/4, m, 66)
}
