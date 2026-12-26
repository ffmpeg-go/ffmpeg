// Loop filter of the VP9 decoder
// Copyright (C) 2013 Ronald S. Bultje <rsbultje gmail com>
// Copyright (C) 2013 Clément Bœsch <u pkh me>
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

// Ported to Go from libavcodec/vp9block.c, vp9lpf.c and vp9dsp_template.c in FFmpeg 9.1.

package vp9

// The kinds of edges in edgeMasks. The first three tell how many samples the filter can change at each side: 8, 4 or 2. The
// last one is for edges in the middle of a unit with 8 samples. They have the same filter as edges4.
const (
	edges16 = iota
	edges8
	edges4
	edgesInside
)

// edgeMasks shows where the loop filter operates in a square with 64x64 samples. The indexes are the row and the kind of the
// edge. Each bit is for one column. All positions are in units of 8 samples of luma.
type edgeMasks [8][4]uint8

// filterSquare has the data of the loop filter for a square with 64x64 samples.
type filterSquare struct {
	levels [64]uint8
	masks  [2][2]edgeMasks // For luma and chroma, for the edges between columns and between rows.
}

// thresholds are the limits of the loop filter for a level.
type thresholds struct {
	edge, inside int32 // The largest differences for which the filter operates.
	high         int32 // Larger differences show that the picture has details.
}

// thresholdsOf calculates the limits for all levels.
//
// Parameters:
//   - sharpness: refer to [header].
func thresholdsOf(sharpness int) (table [64]thresholds) {
	for level := range table {
		inside := level
		if sharpness > 0 {
			inside = min(inside>>uint((sharpness+3)>>2), 9-sharpness)
		}
		inside = max(inside, 1)
		table[level] = thresholds{int32(2*(level+2) + inside), int32(inside), int32(level >> 4)}
	}
	return table
}

// markBlock keeps the level and the edges of the current block for the loop filter.
func (t *tile) markBlock() {
	b, h := &t.block, &t.header
	if h.level == 0 {
		return
	}
	reference := 0
	if !b.intra {
		reference = int(b.references[0]) + 1
	}
	level := h.segments[b.segment].levels[reference][number(b.modes[3] != modeZero)]
	if level == 0 {
		return
	}

	square := &t.filterSquares[b.row>>3*t.squareColumns+b.column>>3]
	row, column := b.row&7, b.column&7
	for y := range b.height {
		levels := square.levels[8*(row+y)+column:][:b.width]
		for x := range levels {
			levels[x] = level
		}
	}
	hasInside := b.intra || !b.skip
	m := edgeMarker{row: row, column: column, width: b.visibleWidth, height: b.visibleHeight, hasInside: hasInside}
	m.mark(&square.masks[0], b.transform)
	if t.smallX || t.smallY {
		m.smallX, m.smallY = number(t.smallX), number(t.smallY)
		m.lastColumn = t.columns&1 != 0 && b.column+b.width >= t.columns
		m.lastRow = t.rows&1 != 0 && b.row+b.height >= t.rows
		m.mark(&square.masks[1], b.chromaTransform)
	}
}

// edgeMarker finds the edges of a block and of its transform blocks for one kind of plane.
type edgeMarker struct {
	row, column         int
	width, height       int
	smallX, smallY      int  // 1 if the plane has half of the samples in this direction.
	lastColumn, lastRow bool // The block is at the end of a frame with an odd size.
	hasInside           bool // The transform blocks have edges.
}

// mark adds the edges to the masks.
//
// The filter operates on 8 samples. Thus, for chroma, it uses pairs of units, and only the first unit of a pair is important.
// The special conditions for frames with an odd size are the same as those of the reference decoder.
//
// Parameters:
//   - masks: the masks for the columns and for the rows.
//   - size: the size of the transform.
func (m edgeMarker) mark(masks *[2]edgeMasks, size int) {
	if size == transform4 && m.smallX|m.smallY != 0 {
		if m.height == m.smallY {
			if m.row&1 != 0 {
				return
			}
			if !m.lastRow {
				m.height++
			}
		}
		if m.width == m.smallX {
			if m.column&1 != 0 {
				return
			}
			if !m.lastColumn {
				m.width++
			}
		}
	}
	first := uint(1) << uint(m.column)
	bits := first<<uint(m.width) - first
	shorter := first<<uint(m.width-1) - first // All columns without the last one.
	columns, rows := masks[0][m.row:][:m.height], &masks[1]
	// Each edge at a multiple of 32 samples has the filter for 4 samples at each side.
	every32Columns, every32Rows := [2]uint{0x11, 0x01}[m.smallX], [2]int{3, 7}[m.smallY]
	rowKind := func(y int) int { return edges4 - number(y&every32Rows == 0) }

	switch {
	case size == transform4 && m.hasInside:
		for i := range columns {
			columns[i][edges8] |= uint8(bits & every32Columns)
			columns[i][edges4] |= uint8(bits &^ every32Columns)
			if m.smallX == 0 {
				columns[i][edgesInside] |= uint8(bits)
			}
			y := m.row + i
			visible := bits
			if m.smallX&m.smallY != 0 && m.lastColumn && y&1 != 0 {
				visible = shorter
			}
			rows[y][rowKind(y)] |= uint8(visible)
			if m.smallY == 0 {
				visible = bits
				if m.smallX != 0 && m.lastColumn {
					visible = shorter
				}
				rows[y][edgesInside] |= uint8(visible)
			}
		}

	case size == transform4:
		for i := range columns {
			columns[i][edges8] |= uint8(first & every32Columns)
			columns[i][edges4] |= uint8(first &^ every32Columns)
		}
		rows[m.row][rowKind(m.row)] |= uint8(bits)

	case !m.hasInside:
		kind := number(size == transform8 || m.width == m.smallX)
		for i := range columns {
			columns[i][kind] |= uint8(first)
		}
		rows[m.row][number(size == transform8 || m.height == m.smallY)] |= uint8(bits)

	default:
		kind := number(size == transform8)
		starts := [4]uint{0xFF, 0x55, 0x11, 0x01}[size+m.smallX-1]
		wide, narrow := bits&starts, uint(0)
		if m.smallX != 0 && size > transform8 && m.width&1 != 0 {
			// The last column is too narrow for the filter with 8 samples at each side.
			wide = shorter & starts
			narrow = bits&starts - wide
		}
		for i := range columns {
			columns[i][kind] |= uint8(wide)
			columns[i][edges8] |= uint8(narrow)
		}
		step := 1 << uint(size+m.smallY-1)
		isOdd := m.smallY != 0 && size > transform8 && m.height&1 != 0
		for y := 0; y < m.height; y += step {
			if isOdd && y == m.height-1 {
				kind = edges8
			}
			rows[m.row+y][kind] |= uint8(bits)
		}
	}
}

// edgeKernel filters an edge. It has two segments with 8 samples of each.
//
// Parameters:
//   - pix: the plane.
//   - at: the position of the first sample after the edge.
//   - across: the distance between two samples in the direction that crosses the edge.
//   - along: the distance between two samples in the direction of the edge.
//   - widths: the number of samples that the filter uses for each segment: 16, 8 or 4. Zero shows that a segment is not filtered.
//   - limits: the thresholds for each segment.
//   - shift: the number of bits in a sample, without the first 8.
//
// The widths and the thresholds are not pointers, because Go allocates memory for each pointer in a call through a variable.
type edgeKernel[P sample] func(pix []P, at, across, along int, widths [2]uint8, limits [2]thresholds, shift uint)

// deblock implements [painter].
func (p *samplePainter[P]) deblock(w *work, row, column int) {
	square := &w.filterSquares[row>>3*w.squareColumns+column>>3]
	for plane := range 3 {
		masks := &square.masks[0]
		if plane > 0 && (w.smallX || w.smallY) {
			masks = &square.masks[1]
		}
		p.deblockColumns(w, square, &masks[0], plane, row, column)
		p.deblockRows(w, square, &masks[1], plane, row, column)
	}
}

// widthOf returns the number of samples that the filter of an edge uses, or zero.
//
// Parameters:
//   - mask: a row of [edgeMasks].
//   - bit: the column.
func widthOf(mask *[4]uint8, bit uint8) uint8 {
	switch {
	case mask[edges16]&bit != 0:
		return 16
	case mask[edges8]&bit != 0:
		return 8
	case mask[edges4]&bit != 0:
		return 4
	}
	return 0
}

// insideWidth returns the number of samples that the filter of an edge in the middle of a unit uses, or zero.
//
// Parameters: refer to [widthOf].
func insideWidth(mask *[4]uint8, bit uint8) uint8 {
	if mask[edgesInside]&bit != 0 {
		return 4
	}
	return 0
}

// deblockColumns filters the edges between the columns of a square.
//
// Parameters:
//   - w: the frame.
//   - square: the data of the square.
//   - masks: the edges.
//   - plane: the plane.
//   - row, column: the position of the square in units of 8 samples of luma.
func (p *samplePainter[P]) deblockColumns(w *work, square *filterSquare, masks *edgeMasks, plane, row, column int) {
	across, down := w.units(plane)
	pix, stride := samplesOf[P](&w.picture.samples)[plane], w.picture.strides[plane]
	start := 4*down*row*stride + 4*across*column
	stepY := 2 / down // The number of units in a segment of an edge.
	for y := 0; y < 8; y += 2 * stepY {
		lines := [2]*[4]uint8{&masks[y], &masks[y+stepY]}
		outside := lines[0][0] | lines[0][1] | lines[0][2] | lines[1][0] | lines[1][1] | lines[1][2]
		if outside|lines[0][edgesInside]|lines[1][edgesInside] == 0 {
			continue
		}
		at := start + 4*down*y*stride
		for x := range 8 {
			bit := uint8(1) << uint(x)
			levels := square.levels[x&^(2-across):] // For chroma, only the first unit of a pair has the level.
			limits := [2]thresholds{w.thresholds[levels[8*y]&63], w.thresholds[levels[8*(y+stepY)]&63]}
			if outside&bit != 0 && column+x > 0 {
				p.filterEdge(pix, at, 1, stride, [2]uint8{widthOf(lines[0], bit), widthOf(lines[1], bit)}, limits, w.shift)
			}
			if across == 2 && (lines[0][edgesInside]|lines[1][edgesInside])&bit != 0 {
				p.filterEdge(pix, at+4, 1, stride, [2]uint8{insideWidth(lines[0], bit), insideWidth(lines[1], bit)}, limits, w.shift)
			}
			at += 4 * across
		}
	}
}

// deblockRows filters the edges between the rows of a square.
//
// Parameters: refer to [samplePainter.deblockColumns].
func (p *samplePainter[P]) deblockRows(w *work, square *filterSquare, masks *edgeMasks, plane, row, column int) {
	across, down := w.units(plane)
	pix, stride := samplesOf[P](&w.picture.samples)[plane], w.picture.strides[plane]
	start := 4*down*row*stride + 4*across*column
	stepX := 2 / across
	for y := range 8 {
		line := &masks[y]
		outside := line[0] | line[1] | line[2]
		if outside|line[edgesInside] == 0 {
			continue
		}
		at := start + 4*down*y*stride
		levels := square.levels[8*(y&^(2-down)):]
		for x := 0; x < 8; x += 2 * stepX {
			first, second := uint8(1)<<uint(x), uint8(1)<<uint(x+stepX)
			limits := [2]thresholds{w.thresholds[levels[x]&63], w.thresholds[levels[x+stepX]&63]}
			if outside&(first|second) != 0 && row+y > 0 {
				p.filterEdge(pix, at, stride, 1, [2]uint8{widthOf(line, first), widthOf(line, second)}, limits, w.shift)
			}
			if down == 2 && line[edgesInside]&(first|second) != 0 {
				widths := [2]uint8{insideWidth(line, first), insideWidth(line, second)}
				p.filterEdge(pix, at+4*stride, stride, 1, widths, limits, w.shift)
			}
			at += 16
		}
	}
}

// difference returns the absolute difference between two numbers.
//
// Parameters:
//   - a, b: the numbers.
func difference(a, b int32) int32 { return max(a-b, b-a) }

// filterEdge is the plain [edgeKernel].
//
// Parameters: refer to edgeKernel.
func filterEdge[P sample](pix []P, at, across, along int, widths [2]uint8, limits [2]thresholds, shift uint) {
	for i, width := range widths {
		if width == 0 {
			continue
		}
		l := limits[i]
		l = thresholds{l.edge << shift, l.inside << shift, l.high << shift}
		for j := range 8 {
			filterSamples(pix, at+(8*i+j)*along, across, int(width), &l, shift)
		}
	}
}

// filterSamples filters the samples along a line that crosses an edge.
//
// Parameters:
//   - pix, at, across, shift: refer to [edgeKernel].
//   - width: the largest number of samples that the filter uses.
//   - l: the thresholds.
func filterSamples[P sample](pix []P, at, across, width int, l *thresholds, shift uint) {
	var v [16]int32 // The first half is before the edge.
	half := max(width/2, 4)
	for i := 8 - half; i < 8+half; i++ {
		v[i] = int32(pix[at+(i-8)*across])
	}
	put := func(i int, value int32) { pix[at+(i-8)*across] = P(value) }
	p3, p2, p1, p0, q0, q1, q2, q3 := v[4], v[5], v[6], v[7], v[8], v[9], v[10], v[11]
	if max(difference(p3, p2), difference(p2, p1), difference(p1, p0), difference(q1, q0), difference(q2, q1),
		difference(q3, q2)) > l.inside || 2*difference(p0, q0)+difference(p1, q1)>>1 > l.edge {
		return
	}

	// isFlat tells if the samples have almost the same value as the samples at the edge.
	isFlat := func(from, to int) bool {
		for i := from; i <= to; i++ {
			if difference(v[7-i], p0) > 1<<shift || difference(v[8+i], q0) > 1<<shift {
				return false
			}
		}
		return true
	}
	if width >= 8 && isFlat(1, 3) {
		reach := 4
		if width == 16 && isFlat(4, 7) {
			reach = 8
		}
		smooth(&v, reach, put)
		return
	}

	const lowest, highest = -128, 127
	clip := func(value int32) int32 { return min(max(value, lowest<<shift), (highest+1)<<shift-1) }
	most := int32(256)<<shift - 1
	hasDetails := difference(p1, p0) > l.high || difference(q1, q0) > l.high
	change := int32(0)
	if hasDetails {
		change = clip(p1 - q1)
	}
	change = clip(3*(q0-p0) + change)
	a, b := min(change+4, 128<<shift-1)>>3, min(change+3, 128<<shift-1)>>3
	put(7, min(max(p0+b, 0), most))
	put(8, min(max(q0-a, 0), most))
	if !hasDetails {
		change = (a + 1) >> 1
		put(6, min(max(p1+change, 0), most))
		put(9, min(max(q1-change, 0), most))
	}
}

// smooth replaces each sample near an edge with the mean value of the samples around it.
//
// Parameters:
//   - v: the samples. The edge is in the middle.
//   - reach: the number of samples at each side that the filter uses. It changes one sample less than this number.
//   - put: writes the sample with an index.
func smooth(v *[16]int32, reach int, put func(i int, value int32)) {
	first, last := v[8-reach], v[7+reach]
	at := func(i int) int32 {
		switch {
		case i < 8-reach:
			return first
		case i > 7+reach:
			return last
		}
		return v[i]
	}
	// The sum has the 2*reach-1 samples around the sample, and the sample one more time.
	start := 8 - reach + 1
	total := int32(reach)
	for i := start - reach + 1; i < start+reach; i++ {
		total += at(i)
	}
	shift := uint(3)
	if reach == 8 {
		shift = 4
	}
	for i := start; i < 7+reach; i++ {
		put(i, (total+v[i])>>shift)
		total += at(i+reach) - at(i-reach+1)
	}
}
