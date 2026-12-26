// Deblocking filter of the H.264 decoder
// Copyright (c) 2003 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libavcodec/h264_loopfilter.c and h264_slice.c in FFmpeg 9.1.

package h264

import "slices"

// alphaLimits and betaLimits are the thresholds for the quantizers from firstFiltered. The filter does nothing for smaller
// quantizers.
const firstFiltered = 16

var alphaLimits = [52 - firstFiltered]uint8{
	4, 4, 5, 6, 7, 8, 9, 10, 12, 13, 15, 17, 20, 22, 25, 28, 32, 36,
	40, 45, 50, 56, 63, 71, 80, 90, 101, 113, 127, 144, 162, 182, 203, 226, 255, 255,
}

var betaLimits = [52 - firstFiltered]uint8{
	2, 2, 2, 3, 3, 3, 3, 4, 4, 4, 6, 6, 7, 7, 8, 8, 9, 9,
	10, 10, 11, 11, 12, 12, 13, 13, 14, 14, 15, 15, 16, 16, 17, 17, 18, 18,
}

// strengthLimits is the largest change of a sample for each quantizer from firstFiltered and for the strengths 1 to 3.
var strengthLimits = [52 - firstFiltered][3]uint8{
	{0, 0, 0}, {0, 0, 1}, {0, 0, 1}, {0, 0, 1}, {0, 0, 1}, {0, 1, 1},
	{0, 1, 1}, {1, 1, 1}, {1, 1, 1}, {1, 1, 1}, {1, 1, 1}, {1, 1, 2},
	{1, 1, 2}, {1, 1, 2}, {1, 1, 2}, {1, 2, 3}, {1, 2, 3}, {2, 2, 3},
	{2, 2, 4}, {2, 3, 4}, {2, 3, 4}, {3, 3, 5}, {3, 4, 6}, {3, 4, 6},
	{4, 5, 7}, {4, 5, 8}, {4, 6, 9}, {5, 7, 10}, {6, 8, 11}, {6, 8, 13},
	{7, 10, 14}, {8, 11, 16}, {9, 12, 18}, {10, 13, 20}, {11, 15, 23}, {13, 17, 25},
}

// filterEdge is an edge that the deblocking filter changes, for all planes.
type filterEdge struct {
	vertical  bool
	x, y      int      // The position in the macroblock, in samples of luma.
	line      int      // The first row, for an edge that uses only some rows of the macroblock.
	step      int      // The distance between two rows that the edge uses.
	run       int      // The number of samples of luma for each strength.
	strengths [4]uint8 // From zero to four. If the first one is four, all are four.
	qp        [3]uint8 // The quantizer for each plane.
	luma      bool     // The edge exists in luma.
	chroma    bool     // The edge exists in the small planes of chroma.

	alpha, beta int // The offsets of the slice for the quantizer.
}

// filteredSlice has the data of a slice that the deblocking filter uses.
type filteredSlice struct {
	mode        filterMode
	alpha, beta int // These offsets change the quantizer that selects the thresholds.
	lowQP       int // The filter does nothing up to this quantizer.
	quantizers  *quantizers
	hasLists    bool // The slice uses two lists.
	blockCounts bool // The numbers of coefficients are not correct for blocks with 64 coefficients.
	// references identifies the picture and the field of each reference. The numbers from 16 are for macroblocks from fields
	// in a frame.
	references [2][48]int32
}

// filter is the deblocking filter for a picture. It filters a row of macroblocks after the decoder has all samples of the
// subsequent row, because the prediction uses samples before the filter.
type filter struct {
	*grid
	painter painter
	picture *picture
	fields  structure
	slices  []filteredSlice // The slices of the current field. The number of the first slice is 1.
	ready   int             // The number of rows that are complete, without a gap from the start of the field.
	next    int             // The next row for the filter.

	skipped []skippedMacroblock
	edges   []filterEdge

	// These fields are for the current macroblock.
	slice      *filteredSlice
	x, y, mb   int
	field      bool
	t          blockType
	top        int
	left       [2]int
	topType    blockType
	leftType   [2]blockType
	qp         [3]uint8
	vectors    [2][5 * cacheWidth]vector
	references [2][5 * cacheWidth]int32
	counts     [5 * cacheWidth]uint8
}

// skippedMacroblock is a macroblock that the filter does not change. If a later slice contains the same macroblock, the owner
// is different and the filter changes it.
type skippedMacroblock struct {
	mb    int
	owner uint16
}

// newFilter makes the filter for a size of the pictures.
//
// Parameters:
//   - g: the data of the macroblocks.
//   - p: the functions for the samples.
func newFilter(g *grid, p painter) *filter { return &filter{grid: g, painter: p} }

// start prepares for a picture or for a field.
//
// Parameters:
//   - p: the picture.
//   - fields: the fields that the decoder decodes now.
func (f *filter) start(p *picture, fields structure) {
	f.picture, f.fields = p, fields
	f.slices, f.skipped = f.slices[:0], f.skipped[:0]
	f.ready, f.next = 0, 0
	for y := range f.height {
		if fields == fullFrame || y&1 == boolInt(fields == bottomField) {
			fillOwners(f.owner[f.at(0, y):][:f.width])
		}
	}
}

// fillOwners marks macroblocks as not decoded.
//
// Parameters:
//   - owners: the numbers of the slices.
func fillOwners(owners []uint16) {
	for i := range owners {
		owners[i] = noOwner
	}
}

// addSlice stores the parameters of a slice.
//
// Parameters:
//   - s: the slice.
func (f *filter) addSlice(s *slice) {
	offsets := s.pps.ChromaOffsets
	f.slices = append(f.slices, filteredSlice{
		mode: s.header.filter, alpha: s.alphaOffset, beta: s.betaOffset, quantizers: s.quantizers,
		lowQP:       15 - min(s.alphaOffset, s.betaOffset) - max(0, offsets[0], offsets[1]) + 6*(int(s.sps.BitDepth)-8),
		hasLists:    s.listCount == 2,
		blockCounts: !s.pps.Arithmetic && s.pps.Transform8x8,
	})
	to := &f.slices[len(f.slices)-1]
	for list := range s.listCount {
		for i := range s.references[list] {
			if r := &s.references[list][i]; r.picture != nil {
				to.references[list][i] = 4*r.picture.id + int32(r.structure&fullFrame)
			}
		}
	}
}

// skip prevents that the filter changes the last macroblocks before an error, as in FFmpeg.
//
// Parameters:
//   - count: the number of macroblocks. All are in the same row, or in the same pair of rows.
//   - x, y: the position of the last one.
func (f *filter) skip(count, x, y int) {
	for ; count > 0; x, count = x-1, count-1 {
		mb := f.at(x, y)
		f.skipped = append(f.skipped, skippedMacroblock{mb, f.owner[mb]})
		if f.picture.adaptive {
			mb += f.stride
			f.skipped = append(f.skipped, skippedMacroblock{mb, f.owner[mb]})
		}
	}
}

// rowStep returns the number of rows of macroblocks that the decoder completes at the same time, or the distance between two
// rows of a field.
func (f *filter) rowStep() int { return 1 + boolInt(f.fields != fullFrame || f.picture.adaptive) }

// isComplete tells if the decoder has all macroblocks of a row, or of a pair of rows.
//
// Parameters:
//   - row: the row, or the number of the pair.
func (f *filter) isComplete(row int) bool {
	y := row*f.rowStep() + boolInt(f.fields == bottomField)
	if y >= f.height {
		return false
	}
	for _, owner := range f.owner[f.at(0, y):][:f.width] {
		if owner == noOwner {
			return false
		}
	}
	return true
}

// finishRow filters the rows for which all samples are available.
func (f *filter) finishRow() {
	for f.isComplete(f.ready) {
		f.ready++
	}
	for ; f.next < f.ready-1; f.next++ {
		f.filterRow(f.next)
	}
}

// finish filters all remaining rows of the picture or of the field.
func (f *filter) finish() {
	for ; f.next*f.rowStep()+boolInt(f.fields == bottomField) < f.height; f.next++ {
		f.filterRow(f.next)
	}
}

// filterRow filters a row of macroblocks, or a pair of rows.
//
// Parameters:
//   - row: the row, or the number of the pair.
func (f *filter) filterRow(row int) {
	first := row*f.rowStep() + boolInt(f.fields == bottomField)
	last := first
	if f.picture.adaptive {
		last++
	}
	for x := range f.width {
		for y := first; y <= last; y++ {
			f.filterMacroblock(x, y)
		}
	}
}

// filterMacroblock filters the edges at the left side, at the top and inside a macroblock.
//
// Parameters:
//   - x, y: the position.
func (f *filter) filterMacroblock(x, y int) {
	f.x, f.y, f.mb = x, y, f.at(x, y)
	owner := f.owner[f.mb]
	if owner == noOwner || len(f.skipped) > 0 && slices.Contains(f.skipped, skippedMacroblock{f.mb, owner}) {
		return
	}
	f.slice = &f.slices[owner-1]
	if f.slice.mode == filterNone {
		return
	}
	f.t = f.picture.motion.types[f.mb]
	f.field = f.t.has(typeField)
	f.findNeighbors(owner)
	if f.isSmooth() {
		return
	}
	f.fillCaches()
	f.qp = f.planeQP(f.mb)
	f.edges = f.edges[:0]
	leftDone := f.picture.adaptive && f.leftType[0] != 0 && f.leftType[0].has(typeField) != f.field
	if leftDone {
		f.addMixedLeft()
	}
	f.addEdges(true, leftDone)
	f.addEdges(false, false)
	for i := range f.edges {
		f.edges[i].alpha, f.edges[i].beta = f.slice.alpha, f.slice.beta
	}
	if len(f.edges) > 0 {
		f.painter.deblock(f.picture, f.picture.locate(x, y, f.field), f.edges)
	}
}

// findNeighbors finds the macroblocks at the top and at the left side.
//
// Parameters:
//   - owner: the number of the slice.
func (f *filter) findNeighbors(owner uint16) {
	types := f.picture.motion.types
	f.top = f.mb - f.stride
	if f.field {
		f.top -= f.stride
	}
	f.left = [2]int{f.mb - 1, f.mb - 1}
	if f.picture.adaptive {
		differ := types[f.mb-1].has(typeField) != f.field
		if f.y&1 == 1 {
			if differ {
				f.left[0] -= f.stride
			}
		} else {
			if f.field && !types[f.top].has(typeField) {
				f.top += f.stride
			}
			if differ {
				f.left[1] += f.stride
			}
		}
	}
	// available tells if the filter can change the edge to a macroblock.
	available := func(mb int) bool {
		if f.slice.mode == filterInside {
			return f.owner[mb] == owner
		}
		return f.owner[mb] != noOwner
	}
	f.topType, f.leftType = 0, [2]blockType{}
	if available(f.top) {
		f.topType = types[f.top]
	}
	if available(f.left[1]) {
		f.leftType = [2]blockType{types[f.left[0]], types[f.left[1]]}
	}
}

// isSmooth tells if the quantizers are so small that the filter does nothing.
func (f *filter) isSmooth() bool {
	qp := f.picture.motion.qp
	own, low := int(qp[f.mb]), f.slice.lowQP
	if own > low {
		return false
	}
	others := [4]int{f.left[0], f.top, f.left[1], f.top - f.stride}
	count := 2
	if f.picture.adaptive {
		count = 4
	}
	for _, mb := range others[:count] {
		if (own+int(qp[mb])+1)>>1 > low {
			return false
		}
	}
	return true
}

// planeQP returns the quantizers of a macroblock for all planes.
//
// Parameters:
//   - mb: the position of the macroblock.
func (f *filter) planeQP(mb int) [3]uint8 {
	qp := uint8(f.picture.motion.qp[mb])
	chroma := &f.slice.quantizers.chroma
	return [3]uint8{qp, chroma[0][qp], chroma[1][qp]}
}

// meanQP returns the quantizers for the edge between the current macroblock and a different one.
//
// Parameters:
//   - mb: the position of the other macroblock.
func (f *filter) meanQP(mb int) [3]uint8 {
	other := f.planeQP(mb)
	for plane := range other {
		other[plane] = (other[plane] + f.qp[plane] + 1) >> 1
	}
	return other
}

// fillCaches gets the vectors, the references and the numbers of coefficients in and around the macroblock.
func (f *filter) fillCaches() {
	if f.t.has(typeIntra) {
		return // The strengths do not depend on this data.
	}
	f.fillMotion(0)
	if f.slice.hasLists {
		f.fillMotion(1)
	}
	counts := &f.counts
	own := &f.grid.counts[f.mb]
	for y := range 4 {
		*(*[4]uint8)(counts[cacheFirst+y*cacheWidth:]) = *(*[4]uint8)(own[4*y:])
	}
	if f.topType != 0 {
		*(*[4]uint8)(counts[cacheFirst-cacheWidth:]) = *(*[4]uint8)(f.grid.counts[f.top][12:])
	}
	if f.leftType[0] != 0 {
		left := &f.grid.counts[f.left[0]]
		for y := range 4 {
			counts[cacheFirst-1+y*cacheWidth] = left[3+4*y]
		}
	}
	if !f.slice.blockCounts {
		return
	}
	// used tells if a quarter of a macroblock contains coefficients.
	used := func(mb, quarter int) uint8 { return uint8(f.coded[mb] >> (12 + quarter) & 1) }
	if f.topType.has(typeLarge) {
		for x := range 4 {
			counts[cacheFirst-cacheWidth+x] = used(f.top, 2+x>>1)
		}
	}
	for y := range 4 {
		if half := y >> 1; f.leftType[half].has(typeLarge) {
			counts[cacheFirst-1+y*cacheWidth] = used(f.left[half], 1+2*half)
		}
	}
	if f.t.has(typeLarge) {
		for quarter := range 4 {
			fillCache(counts[cacheIndex[4*quarter]:], 2, 2, used(f.mb, quarter))
		}
	}
}

// fillMotion gets the vectors and the references.
//
// Parameters:
//   - list: the list of the references.
func (f *filter) fillMotion(list int) {
	m := f.picture.motion
	vectors, references := &f.vectors[list], &f.references[list]
	first := 0
	if f.picture.adaptive && f.field {
		first = 16
	}
	// identify returns the number of the picture for a reference.
	identify := func(mb, quarter int) int32 {
		reference := int(m.references[list][mb][quarter])
		if reference < 0 {
			return listNotUsed
		}
		return f.slices[f.owner[mb]-1].references[list][(first+reference)%48]
	}
	const above, before = cacheFirst - cacheWidth, cacheFirst - 1
	if f.topType.uses(list) {
		*(*[4]vector)(vectors[above:]) = *(*[4]vector)(m.vectors[list][f.top][12:])
		a, b := identify(f.top, 2), identify(f.top, 3)
		*(*[4]int32)(references[above:]) = [4]int32{a, a, b, b}
	} else {
		*(*[4]vector)(vectors[above:]) = [4]vector{}
		*(*[4]int32)(references[above:]) = [4]int32{listNotUsed, listNotUsed, listNotUsed, listNotUsed}
	}
	uses := f.leftType[0].uses(list)
	for y := range 4 {
		at := before + y*cacheWidth
		if uses {
			vectors[at], references[at] = m.vectors[list][f.left[0]][3+4*y], identify(f.left[0], 1+y&2)
		} else {
			vectors[at], references[at] = vector{}, listNotUsed
		}
	}
	if !f.t.uses(list) {
		fillCache(vectors[cacheFirst:], 4, 4, vector{})
		fillCache(references[cacheFirst:], 4, 4, listNotUsed)
		return
	}
	for y := range 4 {
		*(*[4]vector)(vectors[cacheFirst+y*cacheWidth:]) = *(*[4]vector)(m.vectors[list][f.mb][4*y:])
	}
	for quarter := range 4 {
		fillCache(references[cacheIndex[4*quarter]:], 2, 2, identify(f.mb, quarter))
	}
}

// isFar tells if two vectors are different by one sample or more.
//
// Parameters:
//   - a, b: the vectors.
//   - most: the first difference between the rows that is too large, in quarters.
func isFar(a, b vector, most int) bool {
	x, y := int(a.x)-int(b.x), int(a.y)-int(b.y)
	return uint(x+3) >= 7 || uint(y+most-1) >= uint(2*most-1)
}

// movesDifferently tells if two blocks have different references or vectors.
//
// Parameters:
//   - a, b: the positions of the blocks in the caches.
func (f *filter) movesDifferently(a, b int) uint8 {
	most := 4
	if f.field {
		most = 2
	}
	r, v := &f.references, &f.vectors
	differ := r[0][a] != r[0][b] || r[0][a] != listNotUsed && isFar(v[0][a], v[0][b], most)
	if f.slice.hasLists {
		differ = differ || r[1][a] != r[1][b] || isFar(v[1][a], v[1][b], most)
		if differ {
			// The blocks can use the same pictures from different lists.
			differ = r[0][a] != r[1][b] || r[1][a] != r[0][b] ||
				isFar(v[0][a], v[1][b], most) || isFar(v[1][a], v[0][b], most)
		}
	}
	return uint8(boolInt(differ))
}

// addEdges finds the edges of one direction.
//
// Parameters:
//   - vertical: the edges are vertical.
//   - firstDone: the edge at the side of the macroblock is complete.
func (f *filter) addEdges(vertical, firstDone bool) {
	other, otherType := f.top, f.topType
	partType, step, along := type16x8, cacheWidth, 1
	if vertical {
		other, otherType = f.left[0], f.leftType[0]
		partType, step, along = type8x16, 1, cacheWidth
	}
	isIntra := f.t.has(typeIntra)
	// All blocks along an edge have the same vector.
	uniform := type16x16 | partType

	if otherType != 0 && !firstDone {
		if !vertical && f.picture.adaptive && f.y&1 == 0 && !f.field && otherType.has(typeField) {
			f.addMixedTop()
		} else {
			f.addSide(vertical, other, otherType, uniform, step, along)
		}
	}

	// skipped has the edges that are inside a part, thus the vectors on their two sides are the same.
	skipped := 0
	switch {
	case f.t.has(type16x16):
		skipped = 3
	case f.t.has(type16x8 | type8x16):
		skipped = 3
		if f.t.has(partType) {
			skipped = 1
		}
	}
	if skipped == 3 && f.coded[f.mb]&15 == 0 {
		return
	}
	tall := f.picture.chroma == 2
	for i := 1; i < 4; i++ {
		luma := i&1 == 0 || !f.t.has(typeLarge)
		if !luma && (!tall || vertical) {
			continue
		}
		e := filterEdge{
			vertical: vertical, step: 1, run: 4, qp: f.qp, luma: luma,
			chroma: f.picture.chroma == 3 || i&1 == 0 || tall && !vertical,
		}
		if isIntra {
			e.strengths = [4]uint8{3, 3, 3, 3}
		} else {
			at := cacheFirst + i*step
			switch {
			case i&skipped != 0:
			case f.t.has(uniform):
				value := f.movesDifferently(at, at-step)
				e.strengths = [4]uint8{value, value, value, value}
			default:
				for j := range e.strengths {
					e.strengths[j] = f.movesDifferently(at+j*along, at-step+j*along)
				}
			}
			for j := range e.strengths {
				if f.counts[at+j*along]|f.counts[at-step+j*along] != 0 {
					e.strengths[j] = 2
				}
			}
			if e.strengths == [4]uint8{} {
				continue
			}
		}
		if e.y = 4 * i; vertical {
			e.x, e.y = 4*i, 0
		}
		f.edges = append(f.edges, e)
	}
}

// addSide finds the edge between the current macroblock and the macroblock before it.
//
// Parameters:
//   - vertical: the edge is vertical.
//   - other, otherType: the position and the type of the other macroblock.
//   - uniform: the types of macroblocks with only one vector along the edge.
//   - step, along: the distances in the caches across the edge and along it.
func (f *filter) addSide(vertical bool, other int, otherType, uniform blockType, step, along int) {
	e := filterEdge{vertical: vertical, step: 1, run: 4, qp: f.meanQP(other), luma: true, chroma: true}
	switch {
	case (f.t | otherType).has(typeIntra):
		e.strengths = [4]uint8{3, 3, 3, 3}
		if vertical || !(f.t | otherType).has(typeField) {
			e.strengths = [4]uint8{4, 4, 4, 4}
		}
	default:
		switch {
		case !vertical && f.picture.adaptive && f.field != otherType.has(typeField):
			e.strengths = [4]uint8{1, 1, 1, 1}
		case f.t.has(uniform) && otherType.has(uniform):
			value := f.movesDifferently(cacheFirst, cacheFirst-step)
			e.strengths = [4]uint8{value, value, value, value}
		default:
			for j := range e.strengths {
				e.strengths[j] = f.movesDifferently(cacheFirst+j*along, cacheFirst-step+j*along)
			}
		}
		for j := range e.strengths {
			if f.counts[cacheFirst+j*along]|f.counts[cacheFirst-step+j*along] != 0 {
				e.strengths[j] = 2
			}
		}
		if e.strengths == [4]uint8{} {
			return
		}
	}
	f.edges = append(f.edges, e)
}

// addMixedTop finds the edges at the top of a macroblock from a frame, if the pair above it is from fields. The filter uses
// each field of the current macroblock with one macroblock of the pair.
func (f *filter) addMixedTop() {
	types := f.picture.motion.types
	for field := range 2 {
		other := f.mb + (field-2)*f.stride
		e := filterEdge{line: field, step: 2, run: 4, qp: f.meanQP(other), luma: true, chroma: true}
		for j := range e.strengths {
			count := f.grid.counts[other][12+j]
			if f.slice.blockCounts && types[other].has(typeLarge) {
				count = uint8(f.coded[other] >> (14 + j>>1) & 1)
			}
			switch {
			case (f.t | types[other]).has(typeIntra):
				e.strengths[j] = 3
			case count|f.counts[cacheFirst+j] != 0:
				e.strengths[j] = 2
			default:
				e.strengths[j] = 1
			}
		}
		f.edges = append(f.edges, e)
	}
}

// addMixedLeft finds the edges at the left side, if only one of the two pairs is from fields.
func (f *filter) addMixedLeft() {
	var strengths [8]uint8
	for i := range strengths {
		if f.t.has(typeIntra) {
			strengths[i] = 4
			continue
		}
		// row is the row of blocks in the other macroblock.
		half, row := i&1, 2*(f.y&1)+i>>2
		quarter := 1 + 2*(f.y&1)
		if f.field {
			half, row = i>>2, i&3
			quarter = 1 + i&2
		}
		other, otherType := f.left[half], f.leftType[half]
		count := f.grid.counts[other][3+4*row]
		if f.slice.blockCounts && otherType.has(typeLarge) {
			count = uint8(f.coded[other] >> (12 + quarter) & 1)
		}
		switch {
		case otherType.has(typeIntra):
			strengths[i] = 4
		case count|f.counts[cacheFirst+i>>1*cacheWidth] != 0:
			strengths[i] = 2
		default:
			strengths[i] = 1
		}
	}
	for half := range 2 {
		e := filterEdge{vertical: true, run: 2, qp: f.meanQP(f.left[half]), luma: true, chroma: true}
		if f.field {
			e.y, e.step = 8*half, 1
			copy(e.strengths[:], strengths[4*half:])
		} else {
			e.line, e.step = half, 2
			for j := range e.strengths {
				e.strengths[j] = strengths[2*j+half]
			}
		}
		f.edges = append(f.edges, e)
	}
}

// deblock implements [painter].
func (p *samplePainter[P]) deblock(picture *picture, place target, edges []filterEdge) {
	planes := samplesOf[P](picture)
	for i := range edges {
		e := &edges[i]
		for plane := range picture.planeCount() {
			isSmall := plane > 0 && place.width == 8
			if isSmall && !e.chroma || !isSmall && !e.luma {
				continue
			}
			l := &p.limits
			if !p.setLimits(l, e, plane) {
				continue
			}
			x, y, run := e.x, e.y, e.run
			if isSmall {
				x /= 2
				if place.height == 8 {
					y /= 2
				}
				if !e.vertical || place.height == 8 {
					run /= 2
				}
			}
			stride := place.strides[plane]
			line := edge{at: place.at[plane] + (y+e.line)*stride + x, across: stride * e.step, along: 1, run: run}
			if e.vertical {
				line.across, line.along = 1, stride*e.step
			}
			isStrong := e.strengths[0] == 4
			switch pix := planes[plane]; {
			case isSmall && isStrong:
				deblockChromaStrong(pix, line, l)
			case isSmall:
				p.deblockChroma(pix, line, l, p.most)
			case isStrong:
				deblockLumaStrong(pix, line, l)
			default:
				p.deblockLuma(pix, line, l, p.most)
			}
		}
	}
}

// setLimits calculates the thresholds of an edge for one plane. It returns false if the filter does nothing.
//
// Parameters:
//   - l: the output.
//   - e: the edge.
//   - plane: the plane.
func (p *samplePainter[P]) setLimits(l *limits, e *filterEdge, plane int) bool {
	base := int(e.qp[plane]) - 6*(int(p.depth)-8) - firstFiltered
	a, b := min(base+e.alpha, len(alphaLimits)-1), min(base+e.beta, len(betaLimits)-1)
	if a < 0 || b < 0 {
		return false
	}
	shift := p.depth - 8
	l.alpha, l.beta = int32(alphaLimits[a])<<shift, int32(betaLimits[b])<<shift
	for i, strength := range e.strengths {
		if strength == 0 || strength > 3 {
			l.strengths[i] = -1
		} else {
			l.strengths[i] = int32(strengthLimits[a][strength-1]) << shift
		}
	}
	return true
}
