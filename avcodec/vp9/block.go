// Modes of the blocks for the VP9 decoder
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

// Ported to Go from libavcodec/vp9.c and vp9block.c in FFmpeg 9.1.

package vp9

import "github.com/avsuite-go/ffmpeg/avcodec/vpx"

// blockSize is the size of a block. The value is three times the level of the block, plus the partition. The levels are 0 for
// squares of 64 samples to 3 for squares of 8 samples.
type blockSize uint8

// These are the sizes that have special rules.
const (
	size64x64 blockSize = 0
	size32x32 blockSize = 3
	size8x8   blockSize = 9
	size8x4   blockSize = 10
	size4x8   blockSize = 11
	size4x4   blockSize = 12
)

// sizeProperties has the constant data of each [blockSize].
var sizeProperties = [13]struct {
	width, height uint8 // In units of 4 samples.
	above, left   uint8 // The bits show which squares have a partition, for the context of the next partition.
	transform     uint8 // The largest transform.
	group         uint8 // The index of the probabilities of the modes.
}{
	{16, 16, 0x0, 0x0, transform32, 3}, {16, 8, 0x0, 0x8, transform32, 3}, {8, 16, 0x8, 0x0, transform32, 3},
	{8, 8, 0x8, 0x8, transform32, 3}, {8, 4, 0x8, 0xC, transform16, 2}, {4, 8, 0xC, 0x8, transform16, 2},
	{4, 4, 0xC, 0xC, transform16, 2}, {4, 2, 0xC, 0xE, transform8, 1}, {2, 4, 0xE, 0xC, transform8, 1},
	{2, 2, 0xE, 0xE, transform8, 1}, {2, 1, 0xE, 0xF, transform4, 0}, {1, 2, 0xF, 0xE, transform4, 0},
	{1, 1, 0xF, 0xF, transform4, 0},
}

// neighbor has the properties of the block above or at the left side, for one unit of 8 samples. They select the
// probabilities for the current block.
type neighbor struct {
	partition uint8 // Refer to sizeProperties.
	transform uint8
	filter    uint8 // The index in filterTree.
	mode      uint8 // The last mode of the block. This is only for frames with motion.
	reference int8  // The variable reference if there are two.
	skip      bool
	predicted bool // The segment came from the last frame.
	intra     bool
	compound  bool
}

// block has the properties of the current block.
type block struct {
	size                          blockSize
	row, column                   int // In units of 8 samples, the same as the next fields.
	width, height                 int
	visibleWidth, visibleHeight   int // The part in the frame.
	segment                       int
	skip                          bool
	intra                         bool // The block does not use motion.
	compound                      bool // The block uses two references.
	transform, chromaTransform    int
	modes                         [4]uint8 // For each part with 4x4 samples of a block of 8x8 samples.
	chromaMode                    uint8
	filter                        int
	references                    [2]int8 // The indexes in [header.references].
	vectors                       [4][2]vector
	smallestVector, largestVector vector // The limits for predicted vectors.
}

// isSmall tells if the block has parts with different modes.
func (b *block) isSmall() bool { return b.size > size8x8 }

// tile decodes the blocks of one column of tiles.
type tile struct {
	*work
	block
	coder        *vpx.Coder
	coders       []*vpx.Coder // For each row of tiles.
	exhausted    int          // The number of the square that has no data, or -1.
	start, end   int          // The columns, in units of 8 samples.
	left         [8]neighbor
	leftModes    [16]uint8 // For units of 4 samples. This is only for frames without motion.
	leftVectors  [16][2]vector
	leftNonzero  [3][16]bool
	counts       counts
	coefficients [3][64 * 64]int32
	ends         [3][16 * 16]uint16 // The number of coefficients of each transform block, up to the last one that is not zero.
	cache        [32 * 32]uint8     // The sizes of the coefficients, for the contexts of other coefficients.
	painter      painter

	invalidReference bool // A block uses a reference whose size is not permitted.
}

// startRow prepares for a new row of squares with 64x64 samples.
func (t *tile) startRow() {
	first := neighbor{mode: modeNearest}
	for i := range t.left {
		t.left[i] = first
	}
	for i := range t.leftModes {
		t.leftModes[i] = modeMean
	}
	t.leftNonzero = [3][16]bool{}
}

// decodeSquare decodes a square and all of its parts.
//
// Parameters:
//   - row, column: the position in units of 8 samples.
//   - level: the level of the size. Refer to [blockSize].
func (t *tile) decodeSquare(row, column, level int) {
	bit := uint(3 - level)
	context := t.above[column].partition>>bit&1 | t.left[row&7].partition>>bit&1<<1
	p := &t.used.partitions[level][context]
	if t.header.withoutMotion() {
		p = &keyPartitionProbabilities[level][context]
	}
	half := 4 >> uint(level)
	inWidth, inHeight := column+half < t.columns, row+half < t.rows
	partition := partitionSplit
	switch {
	case level == 3 || inWidth && inHeight:
		partition = t.coder.Tree(partitionTree, p[:])
	case inWidth && !t.coder.Bit(p[1]):
		partition = partitionHorizontal
	case !inWidth && inHeight && !t.coder.Bit(p[2]):
		partition = partitionVertical
	}
	t.counts.partitions[level][context][partition]++

	size := blockSize(3*level + partition)
	if level == 3 || partition != partitionSplit {
		t.decodeBlock(row, column, size)
	}
	switch {
	case level == 3:
	case partition == partitionHorizontal && inHeight:
		t.decodeBlock(row+half, column, size)
	case partition == partitionVertical && inWidth:
		t.decodeBlock(row, column+half, size)
	case partition == partitionSplit:
		t.decodeSquare(row, column, level+1)
		if inWidth {
			t.decodeSquare(row, column+half, level+1)
		}
		if inHeight {
			t.decodeSquare(row+half, column, level+1)
		}
		if inWidth && inHeight {
			t.decodeSquare(row+half, column+half, level+1)
		}
	}
}

// decodeBlock decodes one block and makes its samples.
//
// Parameters:
//   - row, column: the position in units of 8 samples.
//   - size: the size.
func (t *tile) decodeBlock(row, column int, size blockSize) {
	b, properties := &t.block, &sizeProperties[size]
	b.size, b.row, b.column = size, row, column
	b.width, b.height = int(properties.width+1)>>1, int(properties.height+1)>>1
	b.visibleWidth, b.visibleHeight = min(b.width, t.columns-column), min(b.height, t.rows-row)
	b.smallestVector = vector{int16(-128 - 64*column), int16(-128 - 64*row)}
	b.largestVector = vector{int16(128 + 64*(t.columns-column-b.width)), int16(128 + 64*(t.rows-row-b.height))}

	t.decodeModes()
	b.chromaTransform = b.transform
	if size := 1 << uint(b.transform); t.smallX && 2*b.width == size || t.smallY && 2*b.height == size {
		b.chromaTransform--
	}
	if b.skip {
		t.clearNonzero()
	} else if !t.decodeCoefficients() && !b.isSmall() && !b.intra {
		b.skip = true
		for i := range b.width {
			t.above[column+i].skip = true
		}
		for i := range b.height {
			t.left[row&7+i].skip = true
		}
	}

	if b.intra {
		t.painter.paintIntra(t)
	} else {
		t.painter.paintInter(t)
	}
	t.markBlock()
}

// neighbors returns the blocks that touch the start of the current block. They are nil if they are not available.
func (t *tile) neighbors() (above, left *neighbor) {
	if t.row > 0 {
		above = &t.above[t.column]
	}
	if t.column > t.start {
		left = &t.left[t.row&7]
	}
	return above, left
}

// decodeModes decodes all properties of the current block that are before the coefficients.
func (t *tile) decodeModes() {
	b, h, c := &t.block, &t.header, t.coder
	above, left := t.neighbors()
	predicted := t.decodeSegment()
	s := &h.segments[b.segment]
	fixed := h.segmented && s.hasReference

	b.skip = h.segmented && s.skip
	if !b.skip {
		context := number(t.above[b.column].skip) + number(t.left[b.row&7].skip)
		b.skip = c.Bit(t.used.skip[context])
		t.counts.skip[context][number(b.skip)]++
	}
	switch {
	case h.withoutMotion():
		b.intra = true
	case fixed:
		b.intra = s.reference == 0
	default:
		context := intraContext(above, left)
		inter := c.Bit(t.used.inter[context])
		t.counts.inter[context][number(inter)]++
		b.intra = !inter
	}
	t.decodeTransform(above, left)

	b.compound = false
	filter := 0
	switch {
	case h.withoutMotion():
		t.decodeKeyModes()
	case b.intra:
		t.decodeIntraModes()
	default:
		if fixed {
			b.references[0] = s.reference - 1
		} else {
			t.decodeReferences(above, left)
		}
		filter = t.decodeMotion(above, left, h.segmented && s.skip)
	}
	t.keepModes(neighbor{
		transform: uint8(b.transform), filter: uint8(filter), mode: b.modes[3], reference: b.contextReference(h),
		skip: b.skip, predicted: predicted, intra: b.intra, compound: b.compound,
	})
}

// contextReference returns the reference that is important for the contexts of the next blocks.
//
// Parameters:
//   - h: the header of the frame.
func (b *block) contextReference(h *header) int8 {
	if b.compound && h.signs[h.variable[0]] {
		return b.references[1]
	}
	return b.references[0]
}

// keepModes keeps the properties of the current block for the next blocks.
//
// Parameters:
//   - n: the properties, without the partition.
func (t *tile) keepModes(n neighbor) {
	b, properties := &t.block, &sizeProperties[t.size]
	n.partition = properties.above
	above := t.above[b.column:][:b.width]
	for i := range above {
		above[i] = n
	}
	n.partition = properties.left
	left := t.left[b.row&7:][:b.height]
	for i := range left {
		left[i] = n
	}
	if !t.header.withoutMotion() {
		t.keepVectors()
	}

	m := motion{vectors: b.vectors[3], references: [2]int8{b.references[0], -1}}
	switch {
	case b.intra:
		m = motion{references: [2]int8{-1, -1}}
	case b.compound:
		m.references[1] = b.references[1]
	default:
		m.vectors[1] = vector{}
	}
	for y := range b.visibleHeight {
		row := t.motion[(b.row+y)*t.stride+b.column:][:b.visibleWidth]
		for x := range row {
			row[x] = m
		}
	}
}

// decodeSegment finds the segment of the current block. It returns true if the segment came from the last frame.
func (t *tile) decodeSegment() (predicted bool) {
	b, h, c := &t.block, &t.header, t.coder
	b.segment = 0
	switch {
	case !h.segmented:
		return false
	case h.withoutMotion():
		if h.updatesMap {
			b.segment = c.Tree(segmentTree, h.mapTree[:])
		}
	case !h.updatesMap || h.predictsMap &&
		c.Bit(h.mapPredictions[number(t.above[b.column].predicted)+number(t.left[b.row&7].predicted)]):
		predicted = true
		if !h.resilient && t.lastSegments != nil {
			segment := uint8(7)
			for y := range b.visibleHeight {
				for _, s := range t.lastSegments[(b.row+y)*t.stride+b.column:][:b.visibleWidth] {
					segment = min(segment, s)
				}
			}
			b.segment = int(segment)
		}
	default:
		b.segment = c.Tree(segmentTree, h.mapTree[:])
	}
	if h.updatesMap || h.withoutMotion() {
		for y := range b.visibleHeight {
			row := t.segments[(b.row+y)*t.stride+b.column:][:b.visibleWidth]
			for x := range row {
				row[x] = uint8(b.segment)
			}
		}
	}
	return predicted
}

// intraContext selects the probability of the flag that a block uses motion.
//
// Parameters:
//   - above, left: refer to [tile.neighbors].
func intraContext(above, left *neighbor) int {
	switch {
	case above != nil && left != nil:
		if above.intra && left.intra {
			return 3
		}
		return number(above.intra || left.intra)
	case above != nil:
		return 2 * number(above.intra)
	case left != nil:
		return 2 * number(left.intra)
	}
	return 0
}

// decodeTransform decodes the size of the transform.
//
// Parameters:
//   - above, left: refer to [tile.neighbors].
func (t *tile) decodeTransform(above, left *neighbor) {
	b, c := &t.block, t.coder
	most := int(sizeProperties[b.size].transform)
	if t.header.transform != transformPerBlock || b.skip && !b.intra {
		b.transform = min(most, t.header.transform)
		return
	}

	if above == nil {
		above = left
	}
	if left == nil {
		left = above
	}
	context := 1
	if above != nil {
		total := 0
		for _, n := range [2]*neighbor{above, left} {
			if n.skip {
				total += most
			} else {
				total += int(n.transform)
			}
		}
		context = number(total > most)
	}
	b.transform = transform4
	decode := func(p []uint8, counts []uint32) {
		for b.transform < most && c.Bit(p[b.transform]) {
			b.transform++
		}
		counts[b.transform]++
	}
	switch most {
	case transform32:
		decode(t.used.transform32[context][:], t.counts.transform32[context][:])
	case transform16:
		decode(t.used.transform16[context][:], t.counts.transform16[context][:])
	case transform8:
		decode(t.used.transform8[context:], t.counts.transform8[context][:])
	}
}

// eachPart calls a function for each part of a block of 8x8 samples, and copies the results to the units of 4 samples.
//
// Parameters:
//   - decode: the function. Its parameter is the number of the unit: 0 and 1 for the upper row, 2 and 3 for the lower row.
func (b *block) eachPart(decode func(i int)) {
	repeat := func(from, to int) { b.modes[to], b.vectors[to] = b.modes[from], b.vectors[from] }
	for i := 0; i < 4; i += 2 {
		if i == 2 && b.size == size4x8 {
			repeat(0, 2)
			repeat(1, 3)
			return
		}
		decode(i)
		if b.size == size8x4 {
			repeat(i, i+1)
		} else {
			decode(i + 1)
		}
	}
}

// decodeKeyModes decodes the modes of a block in a frame without motion. The probabilities depend on the modes of the
// neighbors.
func (t *tile) decodeKeyModes() {
	b, c := &t.block, t.coder
	above, left := t.aboveModes[2*b.column:][:2*b.width], t.leftModes[2*(b.row&7):][:2*b.height]
	if b.isSmall() {
		b.eachPart(func(i int) {
			x, y := i&1, i>>1
			b.modes[i] = uint8(c.Tree(intraTree, keyModeProbabilities[above[x]][left[y]][:]))
			above[x], left[y] = b.modes[i], b.modes[i]
		})
		above[1], left[1] = b.modes[3], b.modes[3]
		above[0], left[0] = b.modes[2], b.modes[1]
	} else {
		mode := uint8(c.Tree(intraTree, keyModeProbabilities[above[0]][left[0]][:]))
		b.modes = [4]uint8{mode, mode, mode, mode}
		for i := range above {
			above[i] = mode
		}
		for i := range left {
			left[i] = mode
		}
	}
	b.chromaMode = uint8(c.Tree(intraTree, keyChromaProbabilities[b.modes[3]][:]))
}

// decodeIntraModes decodes the modes of a block without motion in a frame with motion.
func (t *tile) decodeIntraModes() {
	b, group := &t.block, sizeProperties[t.size].group
	decode := func(i int) {
		b.modes[i] = uint8(t.coder.Tree(intraTree, t.used.luma[group][:]))
		t.counts.luma[group][b.modes[i]]++
	}
	if b.isSmall() {
		b.eachPart(decode)
	} else {
		decode(0)
		b.modes[1], b.modes[2], b.modes[3] = b.modes[0], b.modes[0], b.modes[0]
	}
	mode := b.modes[3]
	b.chromaMode = uint8(t.coder.Tree(intraTree, t.used.chroma[mode][:]))
	t.counts.chroma[mode][b.chromaMode]++
}

// number returns 1 for true and 0 for false.
//
// Parameters:
//   - v: the value.
func number(v bool) int {
	if v {
		return 1
	}
	return 0
}
