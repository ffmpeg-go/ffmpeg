// The estimated costs of pictures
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

// Ported to Go from encoder/slicetype.c in x264 core 165, commit b35605ac.

package x264

import "sync"

// noVector is the first component of the first vector if the lookahead did not search the vectors.
const noVector = 0x7fff

// initLow writes the pictures with half the size for the lookahead, and removes the old results of the lookahead.
//
// Parameters:
//   - f: the source picture.
func (h *coder[P]) initLow(f *frame[P]) {
	// The filter needs one more row and column.
	pix, stride := f.planes[0][f.at[0]:], f.stride
	for y := range f.lines[0] {
		pix[y*stride+f.width] = pix[y*stride+f.width-1]
	}
	copy(pix[f.lines[0]*stride:][:f.width+1], pix[(f.lines[0]-1)*stride:])
	h.k.shrink(&f.low, f.lowAt, f.lowStride, pix, stride, f.lowWidth, f.lowLines)
	f.expandLow()
	for i := range f.costs {
		for j := range f.costs[i] {
			f.costs[i][j], f.costsAQ[i][j] = -1, -1
			if rows := f.rowCosts[i][j]; rows != nil {
				rows[0] = -1
			}
		}
	}
	for list := range f.lowVectors {
		for _, vectors := range f.lowVectors[list] {
			if vectors != nil {
				vectors[0][0] = noVector
			}
		}
	}
}

// estimator estimates the costs of pictures from the pictures with half the size.
type estimator[P sample] struct {
	*coder[P]
	lambda int
	costs  []uint16 // The costs of the components of a vector.
}

// newEstimator prepares the encoder for the estimation of costs.
func (h *coder[P]) newEstimator() *estimator[P] {
	mb, q := &h.mb, lookaheadQuantizer[P]()
	mb.motion, mb.subpixel = MotionDiamond, 2
	if h.param.Analysis.Subpixel > 1 {
		mb.motion, mb.subpixel = min(MotionHexagon, h.param.Analysis.Motion), 4
	}
	mb.chromaMotion = false
	return &estimator[P]{coder: h, lambda: int(lambdaTable[q]), costs: h.costs.vectors[q]}
}

// costSums has the sums of the costs of a part of a picture.
type costSums struct {
	cost, costAQ int
	intra        int   // The number of macroblocks with an intra type.
	rows         []int // The costs of the rows.
}

// add adds the cost of a macroblock.
//
// Parameters:
//   - row: the row.
//   - cost, costAQ: the cost, and the cost with the change of the quantizer.
//   - inside: the macroblock is not at the edge of the picture.
func (s *costSums) add(row, cost, costAQ int, inside bool) {
	s.rows[row] += costAQ
	if inside {
		s.cost += cost
		s.costAQ += costAQ
	}
}

// estimation is the estimation of the cost of a picture. The threads of the lookahead share it.
type estimation[P sample] struct {
	source       *frame[P]
	references   [2]*frame[P]
	distances    [2]int // The distances to the two reference pictures.
	search       [2]bool
	scale        int // The position between the two reference pictures, with 8 bits for the fraction.
	weights      *[3]weight
	intra, inter []costSums // The results of each thread.
}

// tryPair measures the mean of the predictions from the two reference pictures.
//
// Parameters:
//   - m: the searches.
//   - vectors: the vectors.
//   - weightA: the weight of the first prediction.
func (e *estimator[P]) tryPair(m *[2]motion[P], vectors [2]vector, weightA int) int {
	var buffers [2][8 * 8]P
	var pix [2][]P
	var strides [2]int
	for i := range m {
		pix[i], strides[i] = e.k.getLuma(
			buffers[i][:], 8, &m[i].references[0], int(vectors[i][0]), int(vectors[i][1]), 8, 8, &m[0].weights[0],
		)
	}
	e.k.average(buffers[0][:], 8, pix[0], strides[0], pix[1], strides[1], size8x8, weightA)
	return e.compare[size8x8](e.coder.mb.source(0, 0), sourceStride, buffers[0][:], 8)
}

// inside tells if a macroblock is not at the edge of the picture. The macroblocks at the edge are not typical.
//
// Parameters:
//   - x, y: the macroblock.
func (h *coder[P]) inside(x, y int) bool {
	width, height := h.mb.width, h.mb.height
	return x > 0 && x < width-1 && y > 0 && y < height-1 || width <= 2 || height <= 2
}

// scaleForAQ changes a cost for the quantizer of the macroblock.
//
// Parameters:
//   - f: the picture.
//   - at: the macroblock.
//   - cost: the cost.
func (h *coder[P]) scaleForAQ(f *frame[P], at, cost int) int {
	if h.param.Rate.AQ == AQNone {
		return cost
	}
	return (cost*int(f.inverseScales[at]) + 128) >> 8
}

// macroblock estimates the cost of a macroblock.
//
// Parameters:
//   - s: the estimation.
//   - part: the index of the thread.
//   - x, y: the macroblock.
func (e *estimator[P]) macroblock(s *estimation[P], part, x, y int) {
	const bias = 4 // It prevents problems with the rate control for blocks without any cost.
	mb, f := &e.coder.mb, s.source
	at := x + y*mb.width
	position := f.lowAt + 8*(x+y*f.lowStride)
	shift := depthOf[P]() - 8
	inside := e.inside(x, y)
	e.k.copy(mb.source(0, 0), sourceStride, f.low[0][position:], f.lowStride, 8, 8)

	best, used := mostCost, 0
	if s.distances != ([2]int{}) {
		best, used = e.interCost(s, x, y, position)
	}
	if !f.intraCalculated {
		cost := e.intraCost(f, position)>>shift + bias
		f.intraCosts[at] = uint16(cost)
		s.intra[part].add(y-e.sliceStart, cost, e.scaleForAQ(f, at, cost), inside)
	}
	best = best>>shift + bias
	if s.distances[1] == 0 {
		// The intra types are not useful in B pictures.
		if cost := int(f.intraCosts[at]); cost < best {
			best, used = cost, 0
			if inside {
				s.inter[part].intra++
			}
		}
	}
	if s.distances != ([2]int{}) {
		s.inter[part].add(y-e.sliceStart, best, e.scaleForAQ(f, at, best), inside)
	}
	f.lowCosts[s.distances[0]][s.distances[1]][at] = uint16(min(best, costMask) + used<<costShift)
}

// interCost estimates the cost of a macroblock that uses the reference pictures. The second result has a bit for each list that
// the macroblock uses.
//
// Parameters:
//   - s: the estimation.
//   - x, y: the macroblock.
//   - position: the position of the macroblock in the picture with half the size.
func (e *estimator[P]) interCost(s *estimation[P], x, y, position int) (best, used int) {
	h, mb, f := e.coder, &e.coder.mb, s.source
	at := x + y*mb.width
	limit := 2 * h.param.Analysis.VectorRange
	mb.searchMin = [2]int{max(4*(-8*x-12), -limit), max(4*(-8*y-12), -limit)}
	mb.searchMax = [2]int{min(4*(8*(mb.width-x-1)+12), limit-1), min(4*(8*(mb.height-y-1)+12), limit-1)}
	for i := range 2 {
		mb.wholeMin[i], mb.wholeMax[i] = mb.searchMin[i]>>2, mb.searchMax[i]>>2
	}

	pair := s.distances[1] > 0
	weightA := 32
	if h.param.Analysis.WeightedB {
		weightA = 64 - s.scale>>2
	}
	var positions [2][3]reference[P]
	var m [2]motion[P]
	for i := range 1 + toInt(pair) {
		r := s.references[i]
		positions[i][0] = reference[P]{&r.low, position, r.lowStride}
		m[i] = motion[P]{
			size: size8x8, costs: e.costs, references: &positions[i], whole: wholeReference[P]{r.low[0], position}, weights: &noWeights,
		}
	}
	m[0].weights = s.weights
	if s.weights[0].active {
		m[0].whole.pix = f.weighted[0]
	}

	best = mostCost
	try := func(cost, lists int) {
		if cost < best {
			best, used = cost, lists
		}
	}
	coarse := h.param.Analysis.Subpixel <= 1
	if pair {
		var vectors [2]vector
		if list := s.references[1].lowVectors[0][s.distances[0]+s.distances[1]-1]; list[0][0] != noVector {
			for i, v := range list[at] {
				first := (int(v)*s.scale + 128) >> 8
				vectors[0][i] = int16(clip(first, mb.searchMin[i], mb.searchMax[i]))
				vectors[1][i] = int16(clip(int(int16(first-int(v))), mb.searchMin[i], mb.searchMax[i]))
				if coarse {
					vectors[0][i] &^= 1
					vectors[1][i] &^= 1
				}
			}
		}
		try(e.tryPair(&m, vectors, weightA), 3)
		if vectors != ([2]vector{}) {
			try(e.tryPair(&m, [2]vector{}, weightA), 3)
		}
	}
	for list := range 1 + toInt(pair) {
		vectors, costs := f.lowVectors[list][s.distances[list]-1], f.lowVectorCosts[list][s.distances[list]-1]
		if s.search[list] {
			e.searchLow(&m[list], vectors, x, y)
			vectors[at], costs[at] = m[list].vector, int32(m[list].cost)
		} else {
			m[list].vector, m[list].cost = vectors[at], int(costs[at])
		}
		try(m[list].cost, list+1)
	}
	if pair && (m[0].vector != vector{} || m[1].vector != vector{}) {
		try(e.tryPair(&m, [2]vector{m[0].vector, m[1].vector}, weightA)+5*e.lambda, 3)
	}
	return best, used
}

// searchLow finds the vector of a macroblock in the pictures with half the size.
//
// Parameters:
//   - m: the search.
//   - vectors: the vectors of the picture. The macroblocks at the right and below already have their vectors.
//   - x, y: the macroblock.
func (e *estimator[P]) searchLow(m *motion[P], vectors []vector, x, y int) {
	h, width := e.coder, e.coder.mb.width
	at := x + y*width
	var candidates [4]vector
	count := 0
	add := func(at int) {
		candidates[count] = vectors[at]
		count++
	}
	if x < width-1 {
		add(at + 1)
	}
	if y < h.sliceEnd-1 {
		add(at + width)
		if x > 0 {
			add(at + width - 1)
		}
		if x < width-1 {
			add(at + width + 1)
		}
	}
	m.predicted = candidates[0]
	if count > 1 {
		m.predicted = medianVector(candidates[0], candidates[1], candidates[2])
	}
	if m.predicted == (vector{}) {
		// Do not search if the picture did not change.
		r := &m.references[0]
		m.cost = h.compare[size8x8](h.mb.source(0, 0), sourceStride, r.planes[0][r.at:], r.stride)
		if m.cost < 64 {
			m.vector = vector{}
			return
		}
	}
	h.search(m, candidates[:count], nil)
	m.cost -= int(e.costs[len(e.costs)/2])
	if m.vector != (vector{}) {
		m.cost += 5 * e.lambda
	}
}

// intraCost estimates the cost of an intra macroblock.
//
// Parameters:
//   - f: the picture.
//   - position: the position of the macroblock in the picture with half the size.
func (e *estimator[P]) intraCost(f *frame[P], position int) int {
	var pix [9*outputStride + 32]P
	stride := f.lowStride
	copy(pix[:17], f.low[0][position-stride-1:])
	for y := range 8 {
		pix[(y+1)*outputStride] = f.low[0][position+y*stride-1]
	}
	output := pix[outputStride+1:]
	best := mostCost
	measure := func() {
		best = min(best, e.compare[size8x8](e.coder.mb.source(0, 0), sourceStride, output, outputStride))
	}
	predictions := lowPredictions[P]()
	fine := e.param.Analysis.Subpixel > 1
	for mode := predictChromaDC; mode <= predictChromaV+toInt(fine); mode++ {
		predictions[mode](pix[:])
		measure()
	}
	if fine {
		var edges edges8[P]
		filterEdges(pix[:], &edges, hasAll, hasAll)
		for mode := predictDDL; mode <= predictHU; mode++ {
			predict8x8(output, &edges, mode)
			measure()
		}
	}
	return best + 5*e.lambda
}

// The predictions for the blocks of the lookahead do not change with the format of the chroma.
var (
	lowPredictions8  = newPredictionsChroma[uint8](8)
	lowPredictions16 = newPredictionsChroma[uint16](8)
)

// lowPredictions returns the intra predictions for the lookahead.
func lowPredictions[P sample]() *[7]predictFunc[P] {
	if list, ok := any(&lowPredictions8).(*[7]predictFunc[P]); ok {
		return list
	}
	return any(&lowPredictions16).(*[7]predictFunc[P])
}

// rows estimates the costs of the rows of a thread. It starts at the last macroblock, because the encoder uses the vectors for
// its predictions, and the macroblocks at the right and below are not available there.
//
// Parameters:
//   - s: the estimation.
//   - part: the index of the thread.
func (e *estimator[P]) rows(s *estimation[P], part int) {
	mb, p := &e.coder.mb, &e.param.Rate
	edges := toInt(p.MacroblockTree || p.BufferSize != 0 || mb.width <= 2 || mb.height <= 2)
	first, last := max(e.sliceStart, 1-edges), min(e.sliceEnd-1, mb.height-2+edges)
	for y := last; y >= first; y-- {
		for x := mb.width - 2 + edges; x >= 1-edges; x-- {
			e.macroblock(s, part, x, y)
		}
	}
}

// frameCost estimates the cost of a picture.
//
// Parameters:
//   - frames: the pictures in the order of the display.
//   - p0, p1: the indexes of the reference pictures. A P picture has only the first one, and an I picture has none.
//   - b: the index of the picture. It is equal to p1 for an I or a P picture.
func (e *estimator[P]) frameCost(frames []*frame[P], p0, p1, b int) int {
	h, f := e.coder, frames[b]
	d0, d1 := b-p0, p1-b
	buffer := h.param.Rate.BufferSize != 0
	if f.costs[d0][d1] >= 0 && (!buffer || f.rowCosts[d0][d1][0] != -1) {
		return f.costs[d0][d1]
	}
	s := &estimation[P]{
		source: f, references: [2]*frame[P]{frames[p0], frames[p1]}, distances: [2]int{d0, d1}, scale: 128, weights: &noWeights,
	}
	for list, d := range s.distances {
		if d == 0 {
			continue
		}
		first := &f.lowVectors[list][d-1][0]
		if s.search[list] = first[0] == noVector; !s.search[list] {
			continue
		}
		if list == 0 && h.param.Analysis.WeightedP != weightNone && d1 == 0 {
			h.findWeights(f, frames[p0], true)
			s.weights = &f.weights[0]
		}
		first[0] = 0
	}
	if p1 != p0 {
		s.scale = (d0<<8 + (p1-p0)>>1) / (p1 - p0)
	}
	e.runParts(s)

	if d1 == 0 {
		f.intraMacroblocks[d0] = 0
	}
	if !f.intraCalculated {
		f.costs[0][0], f.costsAQ[0][0] = 0, 0
	}
	f.costs[d0][d1], f.costsAQ[d0][d1] = 0, 0
	row := 0
	for i := range s.inter {
		intra, inter := &s.intra[i], &s.inter[i]
		if d1 == 0 {
			f.intraMacroblocks[d0] += inter.intra
		}
		if !f.intraCalculated {
			f.costs[0][0] += intra.cost
			f.costsAQ[0][0] += intra.costAQ
		}
		f.costs[d0][d1] += inter.cost
		f.costsAQ[d0][d1] += inter.costAQ
		if buffer {
			copy(f.rowCosts[d0][d1][row:], inter.rows)
			if !f.intraCalculated {
				copy(f.rowCosts[0][0][row:], intra.rows)
			}
			row += len(inter.rows)
		}
	}
	score := f.costs[d0][d1]
	if d1 != 0 {
		score = score * 100 / (120 + h.param.BBias)
	} else {
		f.intraCalculated = true
	}
	f.costs[d0][d1] = score
	return score
}

// runParts estimates the costs of all rows with the threads of the lookahead.
//
// Parameters:
//   - s: the estimation. It gets the results.
func (e *estimator[P]) runParts(s *estimation[P]) {
	h := e.coder
	count, height := max(h.param.LookaheadThreads, 1), h.mb.height
	s.inter, s.intra = make([]costSums, count), make([]costSums, count)
	run := func(t *coder[P], i int) {
		t.sliceStart, t.sliceEnd = (height*i+count/2)/count, (height*(i+1)+count/2)/count
		s.inter[i].rows, s.intra[i].rows = make([]int, t.sliceEnd-t.sliceStart), make([]int, t.sliceEnd-t.sliceStart)
		worker := *e
		worker.coder = t
		worker.rows(s, i)
	}
	if count == 1 {
		run(h, 0)
		return
	}
	var group sync.WaitGroup
	for i := range count {
		t := h.shared.lookaheadCoder[i]
		t.mb.motion, t.mb.subpixel, t.mb.chromaMotion = h.mb.motion, h.mb.subpixel, false
		group.Go(func() { run(t, i) })
	}
	group.Wait()
}

// recalculate calculates the cost of a picture again after the macroblock tree changed the quantizers.
//
// Parameters:
//   - f: the picture.
//   - d0, d1: the distances to the reference pictures.
func (h *coder[P]) recalculate(f *frame[P], d0, d1 int) (score int) {
	rows, offsets := f.rowCosts[d0][d1], f.quantizerOffsets
	if f.kind.bidirectional() {
		offsets = f.offsetsAQ
	}
	for y := range h.mb.height {
		rows[y] = 0
		for x := range h.mb.width {
			at := x + y*h.mb.width
			cost := (int(f.lowCosts[d0][d1][at]&costMask)*scaleFor(offsets[at]) + 128) >> 8
			rows[y] += cost
			if h.inside(x, y) {
				score += cost
			}
		}
	}
	return score
}
