// HEVC filters after the decoding of the blocks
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

// Ported to Go from libavcodec/hevc/filter.c, hevc/dsp_template.c, h26x/h2656_deblock_template.c and h26x/h2656_sao_template.c in FFmpeg 9.1.

package hevc

import "slices"

// deblockLimits gives the largest change of a sample for a quantizer.
var deblockLimits = [54]uint8{
	0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1,
	1, 1, 1, 1, 1, 1, 1, 1, 2, 2, 2, 2, 3, 3, 3, 3, 4, 4, 4,
	5, 5, 6, 6, 7, 8, 9, 10, 11, 13, 14, 16, 18, 20, 22, 24,
}

// deblockThresholds gives the largest difference in an area without details for a quantizer.
var deblockThresholds = [52]uint8{
	0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 6, 7, 8,
	9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 20, 22, 24, 26, 28, 30, 32, 34, 36,
	38, 40, 42, 44, 46, 48, 50, 52, 54, 56, 58, 60, 62, 64,
}

// deblockLimit returns the largest change of a sample.
//
// Parameters:
//   - q: the quantizer with its offsets.
func deblockLimit(q int) int32 { return int32(deblockLimits[min(max(q, 0), 53)]) }

// findEdges calculates the strengths of the deblocking filter for a transform block. It also finds the edges between the
// prediction blocks in it.
//
// Parameters:
//   - x, y, size: the block in samples of luma.
func (t *tree) findEdges(x, y, size int) {
	s := t.slice
	if s.skipsDeblocking {
		return
	}
	mask := 1<<t.blockBits - 1
	at, count, stride := y>>2*t.unitColumns+x>>2, size/4, t.unitColumns
	acrossTiles := t.pps.Tiles.LoopFilterAcrossTilesFlag
	hasEdge := func(position int, otherSlice, otherTile bool) bool {
		if position == 0 || position&7 != 0 {
			return false
		}
		return position&mask != 0 || !(otherSlice && !s.filtersAcross) && !(otherTile && !acrossTiles)
	}
	lists := &t.picture.lists[s.owner]
	block := y>>t.blockBits*t.columns + x>>t.blockBits
	if hasEdge(y, t.otherSliceAbove, t.otherTileAbove) {
		other := lists
		if y&mask == 0 && t.otherSliceAbove {
			other = &t.picture.lists[t.picture.owners[block-t.columns]]
		}
		for i := range count {
			t.upperEdges[at+i] = t.edgeStrength(at+i, at+i-stride, lists, other)
		}
	}
	if hasEdge(x, t.otherSliceLeft, t.otherTileLeft) {
		other := lists
		if x&mask == 0 && t.otherSliceLeft {
			other = &t.picture.lists[t.picture.owners[block-1]]
		}
		for i := range count {
			unit := at + i*stride
			t.leftEdges[unit] = t.edgeStrength(unit, unit-1, lists, other)
		}
	}
	all := t.picture.motion
	if all[at].lists == 0 {
		return
	}
	for row := 0; row < count; row++ {
		units := all[at+row*stride:][:count]
		if row > 0 && row&1 == 0 {
			above := all[at+(row-1)*stride:][:count]
			for i := range units {
				t.upperEdges[at+row*stride+i] = motionStrength(&units[i], &above[i], lists, lists)
			}
		}
		for i := 2; i < count; i += 2 {
			t.leftEdges[at+row*stride+i] = motionStrength(&units[i], &units[i-1], lists, lists)
		}
	}
}

// edgeStrength returns the strength of the filter for the edge between two transform blocks.
//
// Parameters:
//   - at, other: the indexes of the units of 4x4 samples at the two sides.
//   - lists, otherLists: the references of the two sides.
func (t *tree) edgeStrength(at, other int, lists, otherLists *referenceLists) uint8 {
	a, b := &t.picture.motion[at], &t.picture.motion[other]
	switch {
	case a.lists == 0 || b.lists == 0:
		return 2
	case t.coded[at] || t.coded[other]:
		return 1
	}
	return motionStrength(a, b, lists, otherLists)
}

// isFar tells if the distance between two vectors is one sample or more in one of the directions.
//
// Parameters:
//   - a, b: the vectors.
func isFar(a, b vector) bool {
	x, y := int(a.x)-int(b.x), int(a.y)-int(b.y)
	return uint(x+3) > 6 || uint(y+3) > 6
}

// motionStrength returns 1 if the motion of two blocks is different, and 0 if it is almost the same.
//
// Parameters:
//   - a, b: the motion.
//   - listsA, listsB: the references of the two blocks.
func motionStrength(a, b *motion, listsA, listsB *referenceLists) uint8 {
	if *a == *b && listsA == listsB {
		return 0
	}
	if (a.lists == bothLists) != (b.lists == bothLists) {
		return 1
	}
	order := func(m *motion, lists *referenceLists, list int) int32 {
		return lists.lists[list][m.references[list]&(mostListed-1)].order
	}
	var isDifferent bool
	if a.lists != bothLists {
		listA, listB := int(a.lists>>1), int(b.lists>>1)
		isDifferent = order(a, listsA, listA) != order(b, listsB, listB) || isFar(a.vectors[listA], b.vectors[listB])
	} else {
		a0, a1, b0, b1 := order(a, listsA, 0), order(a, listsA, 1), order(b, listsB, 0), order(b, listsB, 1)
		straight := isFar(a.vectors[0], b.vectors[0]) || isFar(a.vectors[1], b.vectors[1])
		crossed := isFar(a.vectors[0], b.vectors[1]) || isFar(a.vectors[1], b.vectors[0])
		switch {
		case a0 == a1 && a0 == b0 && b0 == b1:
			isDifferent = straight && crossed
		case a0 == b0 && a1 == b1:
			isDifferent = straight
		case a0 == b1 && a1 == b0:
			isDifferent = crossed
		default:
			isDifferent = true
		}
	}
	if isDifferent {
		return 1
	}
	return 0
}

// edgeFunc filters an edge with eight samples of luma. The two halves of the edge can have different limits.
//
// Parameters:
//   - pix: the samples, from the fourth one in front of the edge.
//   - across: the distance between two samples in the direction across the edge.
//   - along: the distance between two samples in the direction along the edge.
//   - threshold: the largest difference in an area without details.
//   - limits: the largest change of a sample for the two halves.
//   - most: the largest value of a sample.
type edgeFunc[P sample] func(pix []P, across, along int, threshold int32, limits [2]int32, most int32)

// deblockRow applies the deblocking filter to a row of coding tree blocks. The three rows of samples at the bottom are not
// complete until the filter operates on the subsequent row.
//
// Parameters:
//   - t: the state of the picture.
//   - row: the number of the row.
func (p *samplePainter[P]) deblockRow(t *tree, row int) {
	top := row << t.blockBits
	bottom := min(top+1<<t.blockBits, t.height)
	for y := top; y < bottom; y += 8 {
		p.deblockEdges(t, 0, y, false)
	}
	for y := max(top, 8); y < bottom; y += 8 {
		p.deblockEdges(t, 0, y, true)
	}
	for plane := 1; plane < t.planes; plane++ {
		step := 8 << t.shiftY[plane]
		for y := top; y < bottom; y += step {
			p.deblockEdges(t, plane, y, false)
		}
		for y := max(top, step); y < bottom; y += step {
			p.deblockEdges(t, plane, y, true)
		}
	}
}

// deblockEdges filters the edges in a row of blocks with 8x8 samples.
//
// Parameters:
//   - t: the state of the picture.
//   - plane: the plane.
//   - y: the first row of the blocks in samples of luma.
//   - isUpper: true for the upper edges of the blocks, false for the left edges.
func (p *samplePainter[P]) deblockEdges(t *tree, plane, y int, isUpper bool) {
	stride := t.picture.strides[plane]
	shiftX, shiftY := t.shiftX[plane], t.shiftY[plane]
	stepX, halfX, halfY := 8<<shiftX, 0, 4<<shiftY
	table, beforeX, beforeY := t.leftEdges, 1, 0
	across, along, start := 1, stride, stepX
	if isUpper {
		table, beforeX, beforeY = t.upperEdges, 0, 1
		across, along, start = stride, 1, 0
		halfX, halfY = 4<<shiftX, 0
	}
	needed := uint8(1)
	if plane > 0 {
		needed = 2
	}
	most := int32(1)<<uint(t.depth) - 1
	scale := uint(t.depth - 8)
	row := y >> 2 * t.unitColumns
	second := halfY>>2*t.unitColumns + halfX>>2
	filters := t.filters[y>>t.blockBits*t.columns:]
	for x := start; x < t.width; x += stepX {
		at := row + x>>2
		strengths := [2]uint8{table[at], 0}
		// The picture can end after the first half.
		if y+halfY < t.height && x+halfX < t.width {
			strengths[1] = table[at+second]
		}
		if strengths[0] < needed && strengths[1] < needed {
			continue
		}
		filter := &filters[x>>t.blockBits]
		quantizer := func(half int) int {
			x, y := x+half*halfX, y+half*halfY
			return (int(t.quantizer[t.square(x, y)]) + int(t.quantizer[t.square(x-beforeX, y-beforeY)]) + 1) >> 1
		}
		var limits [2]int32
		var threshold int32
		q := quantizer(0)
		for i, strength := range strengths {
			if strength < needed {
				continue
			}
			if plane == 0 {
				limits[i] = deblockLimit(q+2*int(strength-1)+int(filter.strength)) << scale
				continue
			}
			offset := t.pps.CbQPOffset
			if plane == 2 {
				offset = t.pps.CrQPOffset
			}
			changed := chromaQuantizer(min(max(quantizer(i)+offset, 0), 57), t.chroma)
			limits[i] = deblockLimit(changed+2+int(filter.strength)) << scale
		}
		run := p.kernels.deblockChroma
		if plane == 0 {
			run = p.kernels.deblockLuma
			threshold = int32(deblockThresholds[min(max(q+int(filter.threshold), 0), 51)]) << scale
		}
		first := y>>shiftY*stride + x>>shiftX - 4*across
		pix := p.planes[plane][max(first, 0):]
		if !t.keepsSamples {
			run(pix, across, along, threshold, limits, most)
			continue
		}
		p.keepSides(pix, across, along, func(half, side int) bool {
			x, y := x+half*halfX, y+half*halfY
			if side == 0 {
				x, y = x-beforeX, y-beforeY
			}
			return x < t.width && y < t.height && t.keeps[t.square(x, y)]
		}, func() { run(pix, across, along, threshold, limits, most) })
	}
}

// keepSides filters an edge but does not change the blocks that must keep their samples.
//
// Parameters:
//   - pix, across, along: refer to [edgeFunc].
//   - keeps: tells if a half of the edge must keep its samples at one side.
//   - filter: the filter.
func (p *samplePainter[P]) keepSides(pix []P, across, along int, keeps func(half, side int) bool, filter func()) {
	var saved [8][8]P
	for i := range saved {
		for j := range saved[i] {
			if at := i*along + j*across; at < len(pix) {
				saved[i][j] = pix[at]
			}
		}
	}
	filter()
	for half := range 2 {
		for side := range 2 {
			if !keeps(half, side) {
				continue
			}
			for i := 4 * half; i < 4*half+4; i++ {
				for j := 4 * side; j < 4*side+4; j++ {
					if at := i*along + j*across; at < len(pix) {
						pix[at] = saved[i][j]
					}
				}
			}
		}
	}
}

// magnitude returns a number without its sign.
//
// Parameters:
//   - v: the number.
func magnitude(v int32) int32 { return max(v, -v) }

// deblockLuma is an [edgeFunc] for luma.
//
// Parameters:
//   - pix, across, along, threshold, limits, most: refer to [edgeFunc].
func deblockLuma[P sample](pix []P, across, along int, threshold int32, limits [2]int32, most int32) {
	for half, change := range limits {
		if change == 0 {
			continue
		}
		part := pix[4*half*along:]
		read := func(line, i int) int32 { return int32(part[line*along+i*across]) }
		// The bend shows how much the samples of a side are different from a straight line.
		bend := func(line, a, b, c int) int32 { return magnitude(read(line, a) - 2*read(line, b) + read(line, c)) }
		before := [2]int32{bend(0, 1, 2, 3), bend(3, 1, 2, 3)}
		after := [2]int32{bend(0, 6, 5, 4), bend(3, 6, 5, 4)}
		if before[0]+after[0]+before[1]+after[1] >= threshold {
			continue
		}
		isFlat := func(line, i int) bool {
			p3, p0, q0, q3 := read(line, 0), read(line, 3), read(line, 4), read(line, 7)
			return magnitude(p3-p0)+magnitude(q3-q0) < threshold>>3 && magnitude(p0-q0) < (5*change+1)>>1 &&
				2*(before[i]+after[i]) < threshold>>2
		}
		if isFlat(0, 0) && isFlat(3, 1) {
			for line := range 4 {
				smoothLine(part[line*along:], across, 2*change)
			}
			continue
		}
		side := (threshold + threshold>>1) >> 3
		changesP1, changesQ1 := before[0]+before[1] < side, after[0]+after[1] < side
		for line := range 4 {
			adjustLine(part[line*along:], across, change, changesP1, changesQ1, most)
		}
	}
}

// smoothLine changes three samples at each side of an edge.
//
// Parameters:
//   - pix, across: refer to [edgeFunc].
//   - change: the largest change of a sample.
func smoothLine[P sample](pix []P, across int, change int32) {
	pix = pix[:7*across+1]
	p3, p2, p1, p0 := int32(pix[0]), int32(pix[across]), int32(pix[2*across]), int32(pix[3*across])
	q0, q1, q2, q3 := int32(pix[4*across]), int32(pix[5*across]), int32(pix[6*across]), int32(pix[7*across])
	near := func(v, old int32) P { return P(min(max(v, old-change), old+change)) }
	pix[across] = near((2*p3+3*p2+p1+p0+q0+4)>>3, p2)
	pix[2*across] = near((p2+p1+p0+q0+2)>>2, p1)
	pix[3*across] = near((p2+2*p1+2*p0+2*q0+q1+4)>>3, p0)
	pix[4*across] = near((p1+2*p0+2*q0+2*q1+q2+4)>>3, q0)
	pix[5*across] = near((p0+q0+q1+q2+2)>>2, q1)
	pix[6*across] = near((2*q3+3*q2+q1+q0+p0+4)>>3, q2)
}

// adjustLine changes one or two samples at each side of an edge.
//
// Parameters:
//   - pix, across: refer to [edgeFunc].
//   - change: the largest change of a sample.
//   - changesP1, changesQ1: true to also change the second sample of the side.
//   - most: the largest value of a sample.
func adjustLine[P sample](pix []P, across int, change int32, changesP1, changesQ1 bool, most int32) {
	pix = pix[:6*across+1]
	p2, p1, p0 := int32(pix[across]), int32(pix[2*across]), int32(pix[3*across])
	q0, q1, q2 := int32(pix[4*across]), int32(pix[5*across]), int32(pix[6*across])
	delta := (9*(q0-p0) - 3*(q1-p1) + 8) >> 4
	if magnitude(delta) >= 10*change {
		return
	}
	delta = min(max(delta, -change), change)
	pix[3*across], pix[4*across] = limit[P](p0+delta, most), limit[P](q0-delta, most)
	half := change >> 1
	if changesP1 {
		pix[2*across] = limit[P](p1+min(max(((p2+p0+1)>>1-p1+delta)>>1, -half), half), most)
	}
	if changesQ1 {
		pix[5*across] = limit[P](q1+min(max(((q2+q0+1)>>1-q1-delta)>>1, -half), half), most)
	}
}

// deblockChroma is an [edgeFunc] for chroma.
//
// Parameters:
//   - pix, across, along, threshold, limits, most: refer to [edgeFunc].
func deblockChroma[P sample](pix []P, across, along int, threshold int32, limits [2]int32, most int32) {
	for half, change := range limits {
		if change == 0 {
			continue
		}
		for i := 4 * half; i < 4*half+4; i++ {
			line := pix[i*along:][:5*across+1]
			p1, p0, q0, q1 := int32(line[2*across]), int32(line[3*across]), int32(line[4*across]), int32(line[5*across])
			delta := min(max((4*(q0-p0)+p1-q1+4)>>3, -change), change)
			line[3*across], line[4*across] = limit[P](p0+delta, most), limit[P](q0-delta, most)
		}
	}
}

// These are the kinds of the sample offsets.
const (
	offsetNone = iota
	offsetBand // The offset depends on the value of the sample.
	offsetEdge // The offset depends on the adjacent samples.
)

// sampleOffset has the offsets that the last filter adds to the samples of a plane.
type sampleOffset struct {
	kind   uint8
	class  uint8    // The first band with an offset, or the direction of the adjacent samples.
	values [4]int16 // The offsets.
}

// offsetDirections gives the position of the first adjacent sample for each direction. The second one is at the opposite side.
var offsetDirections = [4][2]int{{-1, 0}, {0, -1}, {-1, -1}, {1, -1}}

// readSampleOffsets reads the parameters of the last filter for a coding tree block.
//
// Parameters:
//   - x, y: the column and the row of the block.
func (t *tree) readSampleOffsets(x, y int) {
	s := t.slice
	if !s.usesOffsets[0] && !s.usesOffsets[1] {
		return
	}
	position := y*t.columns + x
	filter := &t.filters[position]
	defer func() {
		if s.skipsFilters {
			filter.offsets = [3]sampleOffset{}
		}
	}()
	// The block can have the parameters of an adjacent block.
	from := -1
	if t.hasLeft && t.symbol(contextFilterMerge) {
		from = position - 1
	} else if t.hasAbove && t.symbol(contextFilterMerge) {
		from = position - t.columns
	}
	for plane := range t.planes {
		if !s.usesOffsets[plane] {
			continue
		}
		if from >= 0 {
			filter.offsets[plane] = t.filters[from].offsets[plane]
			continue
		}
		t.readSampleOffset(plane, filter)
	}
}

// readSampleOffset reads the parameters of the last filter for a plane.
//
// Parameters:
//   - plane: the plane.
//   - filter: the output. The parameters of the other plane of chroma must be available.
func (t *tree) readSampleOffset(plane int, filter *blockFilter) {
	offset := &filter.offsets[plane]
	if plane == 2 {
		offset.kind, offset.class = filter.offsets[1].kind, filter.offsets[1].class
	} else if t.symbol(contextFilterType) {
		offset.kind = offsetBand + uint8(t.coder.Direct())
	}
	if offset.kind == offsetNone {
		return
	}
	most := 1<<uint(min(t.depth, 10)-5) - 1
	for i := range offset.values {
		offset.values[i] = int16(t.countDirect(most))
	}
	if offset.kind == offsetBand {
		for i, v := range offset.values {
			if v != 0 {
				offset.values[i] = int16(t.coder.Sign(int32(v)))
			}
		}
		offset.class = uint8(t.coder.Bits(5))
	} else {
		offset.values[2], offset.values[3] = -offset.values[2], -offset.values[3]
		if plane != 2 {
			offset.class = uint8(t.coder.Bits(2))
		}
	}
	scale := t.pps.RangeExtension.Log2SaoOffsetScaleLuma
	if plane > 0 {
		scale = t.pps.RangeExtension.Log2SaoOffsetScaleChroma
	}
	for i := range offset.values {
		offset.values[i] <<= uint(scale)
	}
}

// offsetBorder is the number of rows of luma at the bottom of a row of blocks that are not complete after the deblocking filter.
// The last filter also needs the row below each sample. The number is a multiple of the size of a chroma sample.
const offsetBorder = 4

// addOffsets applies the last filter to a band of the picture. The band is above the bottom of a row of coding tree blocks, thus the
// deblocking filter does not change it again.
//
// Parameters:
//   - t: the state of the picture.
//   - row: the row of coding tree blocks.
func (p *samplePainter[P]) addOffsets(t *tree, row int) {
	top := max(row<<t.blockBits-offsetBorder, 0)
	bottom := (row+1)<<t.blockBits - offsetBorder
	if row == t.rows-1 {
		bottom = t.height
	}
	first := max(row-1, 0) * t.columns
	filters := t.filters[first : (row+1)*t.columns]
	for plane := range t.planes {
		width, height := t.planeSize(plane)
		start, end := top>>t.shiftY[plane], bottom>>t.shiftY[plane]
		stride := t.picture.strides[plane]
		pix := p.planes[plane]
		if len(p.above[plane]) < width {
			p.above[plane], p.kept[plane] = make([]P, width), make([]P, width)
		}
		copy(p.kept[plane], pix[(end-1)*stride:][:width])
		isUsed := func(f blockFilter) bool { return f.offsets[plane].kind != offsetNone }
		if slices.ContainsFunc(filters, isUsed) {
			// The copy has the samples before this filter, with one more row above and below, and one more column at each side.
			copyStride := width + 2
			rows := end - start + 2
			if size := rows*copyStride + vectorPadding; len(p.unfiltered) < size {
				p.unfiltered = make([]P, size)
			}
			copy(p.unfiltered[1:], p.above[plane][:width])
			for i := 1; i < rows; i++ {
				if y := start - 1 + i; y < height {
					copy(p.unfiltered[i*copyStride+1:], pix[y*stride:][:width])
				}
			}
			for blocks := max(row-1, 0); blocks <= row; blocks++ {
				blockTop := blocks << t.blockBits >> t.shiftY[plane]
				blockBottom := (blocks + 1) << t.blockBits >> t.shiftY[plane]
				partTop, partBottom := max(blockTop, start), min(blockBottom, end)
				if partTop < partBottom {
					src := area[P]{p.unfiltered[(partTop-start)*copyStride:], copyStride}
					p.offsetBlocks(t, plane, blocks, partTop, partBottom, src)
				}
			}
		}
		p.above[plane], p.kept[plane] = p.kept[plane], p.above[plane]
	}
}

// offsetBlocks applies the last filter to some rows of samples in a row of coding tree blocks.
//
// Parameters:
//   - t: the state of the picture.
//   - plane: the plane.
//   - row: the row of coding tree blocks.
//   - top, bottom: the first row of samples and the end.
//   - src: the samples before the filter, from the sample at the upper left of the first output sample.
func (p *samplePainter[P]) offsetBlocks(t *tree, plane, row, top, bottom int, src area[P]) {
	width, height := t.planeSize(plane)
	size := 1 << t.blockBits >> t.shiftX[plane]
	stride := t.picture.strides[plane]
	most := int32(1)<<uint(t.depth) - 1
	for column := range t.columns {
		position := row*t.columns + column
		offset := &t.filters[position].offsets[plane]
		if offset.kind == offsetNone {
			continue
		}
		left := column * size
		w, h := min(left+size, width)-left, bottom-top
		dst, from := area[P]{p.planes[plane][top*stride+left:], stride}, area[P]{src.pix[left:], src.stride}
		if offset.kind == offsetBand {
			var bands [32]int16
			for i, v := range offset.values {
				bands[(int(offset.class)+i)&31] = v
			}
			p.kernels.offsetBands(dst, area[P]{from.pix[from.stride+1:], from.stride}, w, h, &bands, uint(t.depth))
		} else {
			direction := offsetDirections[offset.class&3]
			values := [5]int16{offset.values[0], offset.values[1], 0, offset.values[2], offset.values[3]}
			p.kernels.offsetEdges(dst, from, w, h, direction[1]*from.stride+direction[0], &values, most)
			sides := t.usableSides(position, plane, row, column)
			if sides != allSides {
				blockTop := row << t.blockBits >> t.shiftY[plane]
				blockBottom := min((row+1)<<t.blockBits>>t.shiftY[plane], height)
				restoreSides(dst, from, w, h, top == blockTop, bottom == blockBottom, direction, sides)
			}
		}
		if t.keepsSamples {
			p.restoreKept(t, plane, left, top, w, h, dst, from)
		}
	}
}

// allSides has a bit for each of the nine positions around and in a coding tree block.
const allSides = 1<<9 - 1

// sideBit returns the bit for a position around a coding tree block.
//
// Parameters:
//   - x, y: the position from -1 to 1.
func sideBit(x, y int) uint { return 1 << uint(3*(y+1)+x+1) }

// usableSides finds out which adjacent coding tree blocks have samples that the last filter can use. The result has one bit for each
// block.
//
// Parameters:
//   - position: the position of the block.
//   - plane: the plane.
//   - row, column: the position in blocks.
func (t *tree) usableSides(position, plane, row, column int) (sides uint) {
	acrossTiles := t.pps.Tiles.LoopFilterAcrossTilesFlag
	for y := -1; y <= 1; y++ {
		for x := -1; x <= 1; x++ {
			if column+x < 0 || column+x >= t.columns || row+y < 0 || row+y >= t.rows {
				continue
			}
			other := position + y*t.columns + x
			// The flag of the slice that comes last is applicable.
			last := position
			if t.slices[other] > t.slices[position] {
				last = other
			}
			if t.slices[other] != t.slices[position] && !t.filters[last].acrossSlices || t.tiles[other] != t.tiles[position] && !acrossTiles {
				continue
			}
			sides |= sideBit(x, y)
		}
	}
	return sides
}

// restoreSides removes the change of the samples for which an adjacent sample is not available.
//
// Parameters:
//   - dst: the output of the filter.
//   - src: the samples before the filter, from the sample at the upper left of the first output sample.
//   - width, height: the size of the output.
//   - isTop, isBottom: true if the first row or the last row is at the edge of the coding tree block.
//   - direction: the position of the first adjacent sample.
//   - sides: the result of [tree.usableSides].
func restoreSides[P sample](dst, src area[P], width, height int, isTop, isBottom bool, direction [2]int, sides uint) {
	// isUsable tells if an adjacent sample is in a block with available samples.
	isUsable := func(x, y int) bool {
		blockX, blockY := 0, 0
		if x < 0 {
			blockX = -1
		} else if x >= width {
			blockX = 1
		}
		if y < 0 && isTop {
			blockY = -1
		} else if y >= height && isBottom {
			blockY = 1
		}
		return sides&sideBit(blockX, blockY) != 0
	}
	restore := func(x, y int) {
		if !isUsable(x+direction[0], y+direction[1]) || !isUsable(x-direction[0], y-direction[1]) {
			dst.pix[y*dst.stride+x] = src.pix[(y+1)*src.stride+x+1]
		}
	}
	for x := range width {
		restore(x, 0)
		restore(x, height-1)
	}
	for y := range height {
		restore(0, y)
		restore(width-1, y)
	}
}

// restoreKept removes the change of the samples in the blocks that must keep their samples.
//
// Parameters:
//   - t: the state of the picture.
//   - plane: the plane.
//   - left, top, width, height: the position and the size of the output in the plane.
//   - dst: the output of the filter.
//   - src: the samples before the filter, from the sample at the upper left of the first output sample.
func (p *samplePainter[P]) restoreKept(t *tree, plane, left, top, width, height int, dst, src area[P]) {
	for y := range height {
		row := t.square(0, (top+y)<<t.shiftY[plane])
		for x := range width {
			if t.keeps[row+(left+x)<<t.shiftX[plane]>>3] {
				dst.pix[y*dst.stride+x] = src.pix[(y+1)*src.stride+x+1]
			}
		}
	}
}

// offsetBands adds an offset that depends on the value of a sample.
//
// Parameters:
//   - dst: the output.
//   - src: the samples before the filter.
//   - width, height: the size of the output.
//   - bands: the offsets for the 32 parts of the range of a sample.
//   - depth: the number of bits in a sample.
func offsetBands[P sample](dst, src area[P], width, height int, bands *[32]int16, depth uint) {
	most := int32(1)<<depth - 1
	for y := range height {
		out, in := dst.pix[y*dst.stride:][:width], src.pix[y*src.stride:][:width]
		for x, v := range in {
			out[x] = limit[P](int32(v)+int32(bands[v>>(depth-5)&31]), most)
		}
	}
}

// offsetEdges adds an offset that depends on two adjacent samples.
//
// Parameters:
//   - dst: the output.
//   - src: the samples before the filter, from the sample at the upper left of the first output sample.
//   - width, height: the size of the output.
//   - step: the distance from a sample to the first adjacent sample. The other adjacent sample is at the opposite side.
//   - values: the offsets. The index is the number of adjacent samples that are smaller, less the number of those that are larger,
//     plus 2.
//   - most: the largest value of a sample.
func offsetEdges[P sample](dst, src area[P], width, height, step int, values *[5]int16, most int32) {
	for y := range height {
		start := (y+1)*src.stride + 1
		out, in := dst.pix[y*dst.stride:][:width], src.pix[start:][:width]
		a, b := src.pix[start+step:][:width], src.pix[start-step:][:width]
		for x, v := range in {
			kind := 2
			if v > a[x] {
				kind++
			} else if v < a[x] {
				kind--
			}
			if v > b[x] {
				kind++
			} else if v < b[x] {
				kind--
			}
			out[x] = limit[P](int32(v)+int32(values[kind]), most)
		}
	}
}
