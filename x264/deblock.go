// The deblocking filter of the x264 encoder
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

// Ported to Go from common/deblock.c in x264 core 165, commit b35605ac.

package x264

// The tables of this file have 24 entries before the first quantizer of the standard, because the offsets can make the index
// negative.
const deblockTableStart = 24

// alphaTable and betaTable have the limits for the differences between samples at an edge.
var (
	alphaTable = [maxSpecQuantizer + 1 + 36]uint8{
		40: 4, 4, 5, 6, 7, 8, 9, 10, 12, 13, 15, 17, 20, 22, 25, 28, 32, 36, 40, 45, 50, 56, 63, 71, 80, 90, 101, 113, 127, 144,
		162, 182, 203, 226, 255, 255, 255, 255, 255, 255, 255, 255, 255, 255, 255, 255, 255, 255,
	}
	betaTable = [maxSpecQuantizer + 1 + 36]uint8{
		40: 2, 2, 2, 3, 3, 3, 3, 4, 4, 4, 6, 6, 7, 7, 8, 8, 9, 9, 10, 10, 11, 11, 12, 12, 13, 13, 14, 14, 15, 15, 16, 16,
		17, 17, 18, 18, 18, 18, 18, 18, 18, 18, 18, 18, 18, 18, 18, 18,
	}
)

// changeTable has the largest change of a sample. The second index is the strength of the edge minus one.
var changeTable = func() (table [maxSpecQuantizer + 1 + 36][3]int8) {
	values := [...][3]int8{
		{0, 0, 1}, {0, 0, 1}, {0, 0, 1}, {0, 0, 1}, {0, 1, 1}, {0, 1, 1}, {1, 1, 1}, {1, 1, 1}, {1, 1, 1}, {1, 1, 1},
		{1, 1, 2}, {1, 1, 2}, {1, 1, 2}, {1, 1, 2}, {1, 2, 3}, {1, 2, 3}, {2, 2, 3}, {2, 2, 4}, {2, 3, 4}, {2, 3, 4},
		{3, 3, 5}, {3, 4, 6}, {3, 4, 6}, {4, 5, 7}, {4, 5, 8}, {4, 6, 9}, {5, 7, 10}, {6, 8, 11}, {6, 8, 13}, {7, 10, 14},
		{8, 11, 16}, {9, 12, 18}, {10, 13, 20}, {11, 15, 23}, {13, 17, 25},
	}
	for i := range table {
		if at := i - deblockTableStart - 17; at >= 0 {
			table[i] = values[min(at, len(values)-1)]
		}
	}
	return table
}()

// strengths has the strengths of the edges of a macroblock. The indexes are the direction, the edge and the position along the
// edge. The first direction is for the edges between two columns. Interlaced pictures use the last edges for the second field.
type strengths [2][8][4]uint8

// edgeFilter filters the samples along an edge.
//
// Parameters:
//   - pix: the samples.
//   - at: the first sample after the edge.
//   - across, along: the distance between two samples across the edge and along the edge.
//   - alpha, beta: the limits for the differences between samples.
//   - change: the largest change for each quarter of the edge. The filter ignores a quarter with a negative value. For the
//     chroma, it also ignores a quarter with the value zero.
//   - count: the number of samples in a quarter of the edge.
type edgeFilter[P sample] func(pix []P, at, across, along, alpha, beta int, change *[4]int, count int)

// strongFilter filters the samples along an edge of an intra macroblock.
//
// Parameters:
//   - pix, at, across, along, alpha, beta: refer to [edgeFilter].
//   - count: the number of samples in the edge.
type strongFilter[P sample] func(pix []P, at, across, along, alpha, beta, count int)

// filterLuma is the [edgeFilter] for the luma.
//
// Parameters: refer to edgeFilter.
func filterLuma[P sample](pix []P, at, across, along, alpha, beta int, change *[4]int, count int) {
	for _, limit := range change {
		if limit < 0 {
			at += count * along
			continue
		}
		for range count {
			p2, p1, p0 := int(pix[at-3*across]), int(pix[at-2*across]), int(pix[at-across])
			q0, q1, q2 := int(pix[at]), int(pix[at+across]), int(pix[at+2*across])
			if abs(p0-q0) < alpha && abs(p1-p0) < beta && abs(q1-q0) < beta {
				most := limit
				if abs(p2-p0) < beta {
					if limit != 0 {
						pix[at-2*across] = P(p1 + clip((p2+(p0+q0+1)>>1)>>1-p1, -limit, limit))
					}
					most++
				}
				if abs(q2-q0) < beta {
					if limit != 0 {
						pix[at+across] = P(q1 + clip((q2+(p0+q0+1)>>1)>>1-q1, -limit, limit))
					}
					most++
				}
				delta := clip(((q0-p0)*4+p1-q1+4)>>3, -most, most)
				pix[at-across] = clipSample[P](p0 + delta)
				pix[at] = clipSample[P](q0 - delta)
			}
			at += along
		}
	}
}

// filterChroma is the [edgeFilter] for pairs of chroma samples.
//
// Parameters: refer to edgeFilter. The parameter count is the number of pairs.
func filterChroma[P sample](pix []P, at, across, along, alpha, beta int, change *[4]int, count int) {
	for _, limit := range change {
		if limit <= 0 {
			at += count * along
			continue
		}
		for range count {
			for i := at; i < at+2; i++ {
				p1, p0, q0, q1 := int(pix[i-2*across]), int(pix[i-across]), int(pix[i]), int(pix[i+across])
				if abs(p0-q0) < alpha && abs(p1-p0) < beta && abs(q1-q0) < beta {
					delta := clip(((q0-p0)*4+p1-q1+4)>>3, -limit, limit)
					pix[i-across] = clipSample[P](p0 + delta)
					pix[i] = clipSample[P](q0 - delta)
				}
			}
			at += along
		}
	}
}

// filterLumaStrong is the [strongFilter] for the luma.
//
// Parameters: refer to strongFilter.
func filterLumaStrong[P sample](pix []P, at, across, along, alpha, beta, count int) {
	for range count {
		p2, p1, p0 := int(pix[at-3*across]), int(pix[at-2*across]), int(pix[at-across])
		q0, q1, q2 := int(pix[at]), int(pix[at+across]), int(pix[at+2*across])
		if abs(p0-q0) < alpha && abs(p1-p0) < beta && abs(q1-q0) < beta {
			similar := abs(p0-q0) < alpha>>2+2
			if similar && abs(p2-p0) < beta {
				p3 := int(pix[at-4*across])
				pix[at-across] = P((p2 + 2*p1 + 2*p0 + 2*q0 + q1 + 4) >> 3)
				pix[at-2*across] = P((p2 + p1 + p0 + q0 + 2) >> 2)
				pix[at-3*across] = P((2*p3 + 3*p2 + p1 + p0 + q0 + 4) >> 3)
			} else {
				pix[at-across] = P((2*p1 + p0 + q1 + 2) >> 2)
			}
			if similar && abs(q2-q0) < beta {
				q3 := int(pix[at+3*across])
				pix[at] = P((p1 + 2*p0 + 2*q0 + 2*q1 + q2 + 4) >> 3)
				pix[at+across] = P((p0 + q0 + q1 + q2 + 2) >> 2)
				pix[at+2*across] = P((2*q3 + 3*q2 + q1 + q0 + p0 + 4) >> 3)
			} else {
				pix[at] = P((2*q1 + q0 + p1 + 2) >> 2)
			}
		}
		at += along
	}
}

// filterChromaStrong is the [strongFilter] for pairs of chroma samples.
//
// Parameters: refer to strongFilter. The parameter count is the number of pairs.
func filterChromaStrong[P sample](pix []P, at, across, along, alpha, beta, count int) {
	for range count {
		for i := at; i < at+2; i++ {
			p1, p0, q0, q1 := int(pix[i-2*across]), int(pix[i-across]), int(pix[i]), int(pix[i+across])
			if abs(p0-q0) < alpha && abs(p1-p0) < beta && abs(q1-q0) < beta {
				pix[i-across] = P((2*p1 + p0 + q1 + 2) >> 2)
				pix[i] = P((2*q1 + q0 + p1 + 2) >> 2)
			}
		}
		at += along
	}
}

// findStrengths calculates the strengths of the edges of a macroblock that is not intra.
//
// Parameters:
//   - c: the data of the macroblock and its neighbors.
//   - result: gets the strengths.
//   - limitY: the vertical difference between two vectors that makes an edge.
//   - lists: the number of lists.
func findStrengths(c *cache, result *strengths, limitY int16, lists int) {
	for direction := range 2 {
		along, across := 8, 1
		if direction == 1 {
			along, across = 1, 8
		}
		for edge := range 4 {
			at := cacheStart + edge*across
			for i := range 4 {
				result[direction][edge][i] = c.strength(at, at-across, limitY, lists)
				at += along
			}
		}
	}
}

// strength returns the strength of the edge between two blocks.
//
// Parameters:
//   - a, b: the positions of the blocks in the cache.
//   - limitY, lists: refer to [findStrengths].
func (c *cache) strength(a, b int, limitY int16, lists int) uint8 {
	if c.nonzero[a] != 0 || c.nonzero[b] != 0 {
		return 2
	}
	for list := range lists {
		p, q := &c.vectors[list][a], &c.vectors[list][b]
		if c.reference[list][a] != c.reference[list][b] || abs(int(p[0])-int(q[0])) >= 4 || abs(int(p[1])-int(q[1])) >= int(limitY) {
			return 1
		}
	}
	return 0
}

// set changes the strengths of some edges to the same value.
//
// Parameters:
//   - direction, first, count: the edges.
//   - value: the strength.
func (s *strengths) set(direction, first, count int, value uint8) {
	for edge := first; edge < first+count; edge++ {
		s[direction][edge] = [4]uint8{value, value, value, value}
	}
}

// edgeSamples selects the samples of an edge.
type edgeSamples[P sample] struct {
	pix    []P  // The samples.
	at     int  // The first sample after the edge.
	across int  // The distance between two samples across the edge.
	along  int  // The distance between two samples along the edge.
	count  int  // The number of samples or pairs of samples in a quarter of the edge.
	chroma bool // The samples are pairs of chroma samples.
}

// deblocker has the parameters of the filter for one slice.
type deblocker[P sample] struct {
	k              *kernels[P]
	alphaC0Offset  int
	betaOffset     int
	smallQuantizer int    // The filter does nothing in a macroblock with this quantizer or a smaller one.
	change         [4]int // The largest change of a sample for each quarter of the edge.
}

// newDeblocker returns the parameters of the filter for the slice.
func (h *coder[P]) newDeblocker() deblocker[P] {
	d := deblocker[P]{
		k: h.k, alphaC0Offset: h.header.alphaC0Offset - quantizerOffset[P](), betaOffset: h.header.betaOffset - quantizerOffset[P](),
	}
	d.smallQuantizer = 15 - min(d.alphaC0Offset, d.betaOffset) - max(0, h.pps.chromaQuantizerOffset)
	return d
}

// filter filters an edge.
//
// Parameters:
//   - e: the samples.
//   - strength: the strength of each quarter of the edge.
//   - quantizer: the mean quantizer of the two blocks.
//   - strong: use the filter for intra macroblocks.
func (d *deblocker[P]) filter(e edgeSamples[P], strength *[4]uint8, quantizer int, strong bool) {
	index := quantizer + d.alphaC0Offset + deblockTableStart
	alpha := int(alphaTable[index]) << (depthOf[P]() - 8)
	beta := int(betaTable[quantizer+d.betaOffset+deblockTableStart]) << (depthOf[P]() - 8)
	if alpha == 0 || beta == 0 {
		return
	}
	if strong {
		f := pick(e.chroma, d.k.filterChromaStrong, d.k.filterLumaStrong)
		f(e.pix, e.at, e.across, e.along, alpha, beta, 4*e.count)
		return
	}
	if *strength == [4]uint8{} {
		return
	}
	change := &d.change
	for i, s := range strength {
		change[i] = -1
		if s > 0 {
			change[i] = int(changeTable[index][s-1]) << (depthOf[P]() - 8)
		}
		if e.chroma {
			change[i]++
		}
	}
	f := pick(e.chroma, d.k.filterChroma, d.k.filterLuma)
	f(e.pix, e.at, e.across, e.along, alpha, beta, change, e.count)
}

// deblockRow filters the edges of a row of macroblocks in the decoded picture. For pictures with pairs of field macroblocks, it
// filters two rows.
//
// Parameters:
//   - row: the row.
func (h *coder[P]) deblockRow(row int) {
	d := h.newDeblocker()
	for x := range h.mb.width {
		if h.header.mbaff {
			h.deblockMacroblock(&d, x, row)
			h.deblockMacroblock(&d, x, row^1)
		} else {
			h.deblockMacroblock(&d, x, row)
		}
	}
}

// macroblockEdges has the data to filter the edges of one macroblock.
type macroblockEdges[P sample] struct {
	*deblocker[P]
	frame     *frame[P]
	format    chromaFormat
	luma      int // The position of the macroblock in the luma.
	chroma    int // The position of the macroblock in the chroma.
	stride    int // The distance between two rows of the macroblock.
	large     bool
	strengths *strengths
}

// samples returns the samples of an edge.
//
// Parameters:
//   - plane: the plane.
//   - direction: 0 for an edge between two columns, or 1 for an edge between two rows.
//   - edge: the number of the edge.
//
// The result is false if the plane does not have the edge.
func (m *macroblockEdges[P]) samples(plane, direction, edge int) (e edgeSamples[P], ok bool) {
	e = edgeSamples[P]{pix: m.frame.planes[plane], at: m.luma, across: 1, along: m.stride, count: 4}
	distance := 4
	if direction == 1 {
		e.across, e.along = m.stride, 1
	}
	skip := edge&1 != 0 && m.large
	if plane > 0 && m.format != chroma444 {
		// The chroma has pairs of samples. A row has 8 pairs.
		e.chroma, e.at, e.count = true, m.chroma, 2
		e.across, e.along = 2, m.stride
		if direction == 1 {
			e.across, e.along = m.stride, 2
		}
		switch {
		case m.format == chroma420:
			distance = 2
			skip = edge&1 != 0
		case direction == 0:
			distance = 2
			e.count = 4
			skip = edge&1 != 0
		default:
			skip = false
		}
	}
	e.at += edge * distance * e.across
	return e, !skip
}

// filterEdge filters one edge in all planes.
//
// Parameters:
//   - direction, edge: refer to [macroblockEdges.samples].
//   - quantizer, chroma: the quantizers of the luma and the chroma.
//   - strong: use the filter for intra macroblocks.
func (m *macroblockEdges[P]) filterEdge(direction, edge, quantizer, chroma int, strong bool) {
	for plane := range m.frame.planeCount {
		if e, ok := m.samples(plane, direction, edge); ok {
			m.filter(e, &m.strengths[direction][edge], pick(plane == 0, quantizer, chroma), strong)
		}
	}
}

// deblockMacroblock filters the edges of a macroblock in the decoded picture.
//
// Parameters:
//   - d: the parameters of the filter.
//   - x, y: the position of the macroblock.
func (h *coder[P]) deblockMacroblock(d *deblocker[P], x, y int) {
	mb := &h.mb
	h.loadDeblockNeighbors(x, y)
	at := mb.at
	stride := h.output.stride
	interlaced := toInt(mb.interlaced)
	intra := mb.types[at].intra()
	chromaHeight := 16 >> h.chromaShiftY
	m := macroblockEdges[P]{
		deblocker: d, frame: h.output, format: h.sps.chroma, large: mb.largeTransforms[at],
		stride: stride << interlaced, strengths: h.strengthsAt(x, y),
		luma:   h.output.at[0] + 16*(x+y*stride),
		chroma: h.output.at[1] + 16*x + chromaHeight*y*stride,
	}
	if y&interlaced != 0 {
		m.luma -= 15 * stride
		m.chroma -= (chromaHeight - 1) * stride
	}
	quantizer := int(mb.quantizers[at])
	chroma := int(h.chromaQuantizer[quantizer])
	onlyFirst := mb.partitions[at] == part16x16 && mb.patterns[at] == 0 && !intra || quantizer <= d.smallQuantizer
	inner := func(direction int) {
		if !onlyFirst {
			for edge := 1; edge < 4; edge++ {
				m.filterEdge(direction, edge, quantizer, chroma, false)
			}
		}
	}
	// mean returns the mean quantizers of the macroblock and a neighbor.
	mean := func(neighbor int) (int, int) {
		q := int(mb.quantizers[neighbor])
		return (quantizer + q + 1) >> 1, (chroma + int(h.chromaQuantizer[q]) + 1) >> 1
	}

	if mb.neighbors&hasLeft != 0 {
		if h.header.mbaff && mb.fields[mb.left[0]] != mb.interlaced {
			h.deblockMixedLeft(&m, intra, mean)
		} else {
			q, qc := mean(at - 1)
			m.filterEdge(0, 0, q, qc, intra || mb.types[at-1].intra())
		}
	}
	inner(0)
	if mb.neighbors&hasTop != 0 {
		switch {
		case h.header.mbaff && y&1 == 0 && !mb.interlaced && mb.fields[mb.top]:
			// The macroblocks above have fields. Filter the edge one time for each field.
			fields := m
			fields.stride = 2 * stride
			for field := range 2 {
				neighbor := at - (2-field)*mb.stride
				q, qc := mean(neighbor)
				if intra || mb.types[neighbor].intra() {
					m.strengths.set(1, 4*field, 1, 3)
				}
				for plane := range h.output.planeCount {
					e, _ := fields.samples(plane, 1, 0)
					e.at += field * stride
					m.filter(e, &m.strengths[1][4*field], pick(plane == 0, q, qc), false)
				}
			}
		default:
			q, qc := mean(mb.top)
			strong := intra || mb.types[mb.top].intra()
			if strong && h.header.mbaff && (mb.interlaced || mb.fields[mb.top]) {
				m.strengths.set(1, 0, 1, 3)
				strong = false
			}
			m.filterEdge(1, 0, q, qc, strong)
		}
	}
	inner(1)
}

// deblockMixedLeft filters the left edge of a macroblock if only one of the two macroblocks at the edge has fields.
//
// Parameters:
//   - m: the edges.
//   - intra: the macroblock is an intra macroblock.
//   - mean: returns the mean quantizers of the macroblock and a neighbor.
func (h *coder[P]) deblockMixedLeft(m *macroblockEdges[P], intra bool, mean func(neighbor int) (int, int)) {
	stride := h.output.stride
	for half, neighbor := range h.mb.left {
		q, qc := mean(neighbor)
		strong := intra || h.mb.types[neighbor].intra()
		for plane := range h.output.planeCount {
			e, _ := m.samples(plane, 0, 0)
			// Each half of the edge has a half of the samples. A row of the neighbor is at each second row of the picture, or the
			// macroblock itself has fields.
			rows := pick(plane == 0 || m.format == chroma444, 16, 16>>h.chromaShiftY)
			e.along = 2 * stride
			e.count = rows / 8
			if half == 1 {
				e.at += pick(h.mb.interlaced, rows, 1) * stride
			}
			m.filter(e, &m.strengths[0][4*half], pick(plane == 0, q, qc), strong)
		}
	}
}

// loadDeblockNeighbors finds the neighbors of a macroblock for the filter.
//
// Parameters:
//   - x, y: the position of the macroblock.
func (h *coder[P]) loadDeblockNeighbors(x, y int) {
	mb := &h.mb
	acrossSlices := h.header.disableDeblocking != 2
	mb.neighbors = 0
	mb.at = y*mb.stride + x
	mb.interlaced = h.param.Interlaced && mb.fields[mb.at]
	interlaced := toInt(mb.interlaced)
	mb.topRow = y - 1<<interlaced
	mb.top = x + mb.stride*mb.topRow
	mb.left = [2]int{mb.at - 1, mb.at - 1}
	// A different thread can encode the row above the first row of the slice at the same time.
	topKnown := acrossSlices || mb.topRow >= h.sliceStart
	if h.header.mbaff {
		mixed := x > 0 && mb.fields[mb.at-1] != mb.interlaced
		if y&1 != 0 {
			if mixed {
				mb.left[0] -= mb.stride
			}
		} else {
			if mb.top >= 0 && topKnown && mb.interlaced && !mb.fields[mb.top] {
				mb.top += mb.stride
				mb.topRow++
			}
			if mixed {
				mb.left[1] += mb.stride
			}
		}
	}
	if x > 0 && (acrossSlices || mb.slices[mb.left[0]] == mb.slices[mb.at]) {
		mb.neighbors |= hasLeft
	}
	if y > interlaced && topKnown && (acrossSlices || mb.slices[mb.top] == mb.slices[mb.at]) {
		mb.neighbors |= hasTop
	}
}

// deblockCandidate filters the inner edges of the macroblock that the encoder examines. The decision then uses samples that are
// similar to the final samples.
func (h *coder[P]) deblockCandidate() {
	mb := &h.mb
	d := h.newDeblocker()
	intra := mb.kind.intra()
	if mb.partition == part16x16 && mb.lumaPattern == 0 && !intra || mb.quantizer <= d.smallQuantizer {
		return
	}
	s := mb.cache.strengths
	if intra {
		s.set(0, 1, 3, 3)
		s.set(1, 1, 3, 3)
	} else {
		h.k.findStrengths(&mb.cache, s, int16(4>>toInt(mb.interlaced)), pick(h.header.kind == sliceB, 2, 1))
	}
	for direction := range 2 {
		for edge := 1; edge < 4; edge++ {
			if edge&1 != 0 && mb.largeTransform {
				continue
			}
			across, along := 1, outputStride
			if direction == 1 {
				across, along = along, across
			}
			for plane := range pick(h.sps.chroma == chroma444, 3, 1) {
				e := edgeSamples[P]{
					pix: mb.pic.output[:], at: mb.pic.outputAt[plane] + 4*edge*across, across: across, along: along, count: 4,
				}
				d.filter(e, &s[direction][edge], pick(plane == 0, mb.quantizer, mb.chromaQuantizer), false)
			}
		}
	}
}
