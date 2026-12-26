// HEVC blocks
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

// Ported to Go from libavcodec/hevc/hevcdec.c, hevc/cabac.c and hevc/filter.c in FFmpeg 9.1.

package hevc

import (
	"github.com/avsuite-go/ffmpeg/avcodec/cabac"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// These are the divisions of a coding block into parts with their own motion.
const (
	partWhole = iota
	partRows
	partColumns
	partQuarters
	partRowAbove // The upper part has a quarter of the rows.
	partRowBelow
	partColumnLeft
	partColumnRight
)

// contexts has the state of the arithmetic decoding.
type contexts struct {
	states [contextCount]uint8
	rice   [4]uint8 // The statistics of the sizes of the coefficients.
}

// start sets the state at the start of a slice.
//
// Parameters:
//   - s: the slice.
func (c *contexts) start(s *slice) {
	kind := sliceI - s.kind
	if s.swapsContexts && s.kind != sliceI {
		kind ^= 3
	}
	for i, v := range &initialContexts[kind] {
		c.states[i] = cabac.InitialState(int(v>>4)*5-45, int(v&15)<<3-16, min(max(s.quantizer, 0), 51))
	}
	c.rice = [4]uint8{}
}

// tables has the properties of the blocks of a picture that the decoder needs for the subsequent blocks and for the filters.
type tables struct {
	skipped   []bool  // For each unit of 8x8 samples: the block has the motion of a different block and no residual.
	depths    []uint8 // For each unit of 8x8 samples: the number of divisions of the coding tree block.
	quantizer []int8  // For each unit of 8x8 samples.
	keeps     []bool  // For each unit of 8x8 samples: the filters do not change the samples.
	modes     []uint8 // For each unit of 4x4 samples: the mode of the prediction from adjacent samples.
	coded     []bool  // For each unit of 4x4 samples: the transform block has a residual for luma.

	// These are the strengths of the deblocking filter from 0 to 2 for the left edge and the upper edge of each unit of 4x4 samples.
	leftEdges  []uint8
	upperEdges []uint8

	slices  []int32       // For each coding tree block: the address of the first block of its slice, or -1.
	filters []blockFilter // For each coding tree block.
}

// blockFilter has the parameters of the filters for a coding tree block.
type blockFilter struct {
	strength, threshold int8 // The offsets of the deblocking filter.
	acrossSlices        bool // The filter can use the samples of other slices.
	offsets             [3]sampleOffset
}

// prepare changes the tables to the values at the start of a picture.
//
// Parameters:
//   - l: the layout of the picture.
func (t *tables) prepare(l *layout) {
	units, squares, blocks := l.unitColumns*l.unitRows, l.squareColumns*(l.height/8), l.columns*l.rows
	t.skipped, t.depths = cleared(t.skipped, squares), cleared(t.depths, squares)
	t.quantizer, t.keeps = cleared(t.quantizer, squares), cleared(t.keeps, squares)
	t.modes, t.coded = cleared(t.modes, units), cleared(t.coded, units)
	t.leftEdges, t.upperEdges = cleared(t.leftEdges, units), cleared(t.upperEdges, units)
	t.filters, t.slices = cleared(t.filters, blocks), cleared(t.slices, blocks)
	for i := range t.slices {
		t.slices[i] = -1
	}
}

// fillSquare sets the elements of a table for a square block.
//
// Parameters:
//   - table: the table.
//   - stride: the number of elements for one row.
//   - start: the index of the first element.
//   - size: the number of elements in a row of the block.
//   - value: the value.
func fillSquare[T any](table []T, stride, start, size int, value T) {
	for range size {
		row := table[start : start+size]
		for i := range row {
			row[i] = value
		}
		start += stride
	}
}

// tree decodes the coding tree blocks of a picture.
type tree struct {
	*layout
	tables
	picture *picture
	slice   *slice
	painter painter
	coder   cabac.Decoder
	contexts
	memory transformMemory
	saved  contexts // The state after the second block of the row above, if the picture starts again at each row.

	// These fields are for the current coding tree block.
	endX, endY                                     int // The first sample after the tile, and after the row of coding tree blocks.
	hasLeft, hasAbove, hasAboveLeft, hasAboveRight bool
	otherSliceLeft, otherSliceAbove                bool // The adjacent block is in a different slice.
	otherTileLeft, otherTileAbove                  bool

	// These fields are for the current quantizer group.
	quantizerDelta   int
	hasDelta         bool // The stream has the difference of the quantizer.
	firstGroup       bool // This is the first group of a slice, a tile or a row.
	lastQuantizer    int  // The quantizer of the last block in the previous group.
	currentQuantizer int
	chromaOffsets    [3]int // The offsets of the quantizer for the planes.
	hasChromaOffsets bool

	// These fields are for the current coding block.
	x, y, size  int
	bits        uint // The logarithm of the size.
	treeDepth   int
	intra       bool
	isSkipped   bool
	isBypassed  bool // The stream has the samples without a loss.
	isMerged    bool // The last prediction block has the motion of a different block.
	partition   int
	lumaModes   [4]uint8
	chromaModes [4]uint8
	usesLuma    [4]bool // The mode of chroma is the same as that of luma.

	unit transformUnit
	residual
}

// symbol reads a symbol.
//
// Parameters:
//   - context: the number of the context.
func (t *tree) symbol(context int) bool { return t.coder.Symbol(&t.states[context]) != 0 }

// countSymbols reads symbols until the first zero. The result is the number of ones.
//
// Parameters:
//   - context: the number of the first context.
//   - different: the number of symbols that have their own context.
//   - most: the largest result.
func (t *tree) countSymbols(context, different, most int) (count int) {
	for count < most && t.symbol(context+min(count, different-1)) {
		count++
	}
	return count
}

// countDirect reads symbols without a context until the first zero. The result is the number of ones.
//
// Parameters:
//   - most: the largest result.
func (t *tree) countDirect(most int) (count int) {
	for count < most && t.coder.Direct() != 0 {
		count++
	}
	return count
}

// decodeSlice decodes a slice segment.
//
// Parameters:
//   - s: the slice.
//   - finished: the function that the decoder calls after each coding tree block, with its position.
func (t *tree) decodeSlice(s *slice, finished func(position int)) error {
	t.slice = s
	address := int(t.addresses[s.start])
	if s.dependent && (address == 0 || t.slices[t.positions[address-1]] != int32(s.first)) {
		return invalid("sequence of the slices")
	}
	t.firstGroup = !s.dependent
	if !t.pps.CuQPDeltaEnabledFlag {
		t.currentQuantizer = s.quantizer
	}
	t.chromaOffsets = [3]int{}
	if !t.coder.Open(s.data) {
		return invalid("start of a slice")
	}
	for first := address; address < len(t.positions); address++ {
		if err := t.decodeTreeBlock(address, address == first); err != nil {
			return err
		}
		more := !t.coder.End()
		finished(int(t.positions[address]))
		if !more {
			break
		}
	}
	return nil
}

// decodeTreeBlock decodes a coding tree block.
//
// Parameters:
//   - address: the address of the block.
//   - first: true for the first block of a slice segment.
func (t *tree) decodeTreeBlock(address int, first bool) error {
	s, position := t.slice, int(t.positions[address])
	t.enter(position, address)
	err := t.startBlock(position, address, first)
	if err == nil {
		x, y := position%t.columns, position/t.columns
		t.picture.owners[position] = s.owner
		t.filters[position] = blockFilter{strength: s.filterStrength, threshold: s.filterThreshold, acrossSlices: s.filtersAcross}
		t.readSampleOffsets(x, y)
		err = t.divide(x<<t.blockBits, y<<t.blockBits, t.blockBits, 0)
	}
	if err != nil {
		t.slices[position] = -1
		return err
	}
	if t.pps.EntropyCodingSyncEnabledFlag && position%t.columns > 0 && !t.isRowStart(position) && t.isRowStart(position-1) {
		t.saved = t.contexts
	}
	return nil
}

// enter finds out which adjacent coding tree blocks are available.
//
// Parameters:
//   - position: the position of the block.
//   - address: the address of the block.
func (t *tree) enter(position, address int) {
	x, y := position%t.columns, position/t.columns
	inSlice := position - t.slice.first
	t.slices[position] = int32(t.slice.first)
	if address > 0 && t.tiles[position] != t.tiles[t.positions[address-1]] || t.pps.EntropyCodingSyncEnabledFlag && t.isRowStart(position) {
		t.firstGroup = true
	}
	t.endX, t.endY = int(t.columnEnds[x]), min((y+1)<<t.blockBits, t.height)

	tile, own := t.tiles[position], t.slices[position]
	sameTile := func(other int) bool { return t.tiles[other] == tile }
	above := position - t.columns
	t.otherTileLeft, t.otherSliceLeft = x > 0 && !sameTile(position-1), x > 0 && t.slices[position-1] != own
	t.otherTileAbove, t.otherSliceAbove = y > 0 && !sameTile(above), y > 0 && t.slices[above] != own
	t.hasLeft = x > 0 && inSlice > 0 && !t.otherTileLeft
	t.hasAbove = y > 0 && inSlice >= t.columns && !t.otherTileAbove
	t.hasAboveRight = y > 0 && inSlice+1 >= t.columns && x+1 < t.columns && sameTile(above+1)
	t.hasAboveLeft = x > 0 && y > 0 && inSlice-1 >= t.columns && sameTile(above-1)
}

// startBlock prepares the arithmetic decoding for a coding tree block.
//
// Parameters:
//   - position: the position of the block.
//   - address: the address of the block.
//   - first: true for the first block of a slice segment.
func (t *tree) startBlock(position, address int, first bool) error {
	newTile, newRow := t.startsPart(position, address)
	if first {
		if !t.slice.dependent || newTile {
			t.contexts.start(t.slice)
		} else if newRow {
			t.startRow(position)
		}
		return nil
	}
	if !newTile && !newRow {
		return nil
	}
	t.coder.End()
	if _, ok := t.coder.Skip(0); !ok {
		return invalid("start of a part of a slice")
	}
	if newTile {
		t.contexts.start(t.slice)
	} else {
		t.startRow(position)
	}
	return nil
}

// startsPart tells if the arithmetic decoding starts again at a block, because the block is the first one of a tile or of a row.
//
// Parameters:
//   - position: the position of the block.
//   - address: the address of the block.
func (t *tree) startsPart(position, address int) (newTile, newRow bool) {
	newTile = address > 0 && t.pps.TilesEnabledFlag && t.tiles[position] != t.tiles[t.positions[address-1]]
	return newTile, t.pps.EntropyCodingSyncEnabledFlag && t.isRowStart(position)
}

// isRowStart tells if a coding tree block is the first one in a row of its tile.
//
// Parameters:
//   - position: the position of the block.
func (t *tree) isRowStart(position int) bool {
	return position%t.columns == 0 || t.tiles[position] != t.tiles[position-1]
}

// startRow changes the state of the arithmetic decoding to the one after the second block of the row above.
//
// Parameters:
//   - position: the position of the first block in the row.
func (t *tree) startRow(position int) {
	// The state is not available if the tile has only one column.
	x := position % t.columns
	if x+1 == t.columns || t.tiles[position+1] != t.tiles[position] {
		t.contexts.start(t.slice)
		return
	}
	t.contexts = t.saved
}

// divide decodes a coding tree block or a part of it. The function calls itself for the four quarters of a block.
//
// Parameters:
//   - x, y: the position in samples of luma.
//   - bits: the logarithm of the size.
//   - depth: the number of divisions.
func (t *tree) divide(x, y int, bits uint, depth int) error {
	size := 1 << bits
	divided := bits > t.leastBits
	if divided && x+size <= t.width && y+size <= t.height {
		divided = t.readDivision(x, y, depth)
	}
	if t.pps.CuQPDeltaEnabledFlag && size > t.quantizerMask {
		t.hasDelta, t.quantizerDelta = false, 0
	}
	if t.slice.hasChromaOffsets && int(bits) >= int(t.blockBits)-t.pps.RangeExtension.DiffCuChromaQPOffsetDepth {
		t.hasChromaOffsets = false
	}
	if !divided {
		t.x, t.y, t.size, t.bits, t.treeDepth = x, y, size, bits, depth
		return t.decodeBlock()
	}
	half := size / 2
	for i := range 4 {
		partX, partY := x+i&1*half, y+i>>1*half
		if partX < t.width && partY < t.height {
			if err := t.divide(partX, partY, bits-1, depth+1); err != nil {
				return err
			}
		}
	}
	if (x+size)&t.quantizerMask == 0 && (y+size)&t.quantizerMask == 0 {
		t.lastQuantizer = t.currentQuantizer
	}
	return nil
}

// square returns the index of the unit with 8x8 samples at a position.
//
// Parameters:
//   - x, y: the position in samples of luma.
func (l *layout) square(x, y int) int { return y>>3*l.squareColumns + x>>3 }

// adjacent tells if the blocks to the left of a position and above it are available.
//
// Parameters:
//   - x, y: the position in samples of luma.
func (t *tree) adjacent(x, y int) (left, above bool) {
	mask := 1<<t.blockBits - 1
	return t.hasLeft || x&mask != 0, t.hasAbove || y&mask != 0
}

// readDivision reads if a block has four parts.
//
// Parameters:
//   - x, y, depth: refer to [tree.divide].
func (t *tree) readDivision(x, y, depth int) bool {
	left, above := t.adjacent(x, y)
	context, at := contextSplit, t.square(x, y)
	if left && int(t.depths[at-1]) > depth {
		context++
	}
	if above && int(t.depths[at-t.squareColumns]) > depth {
		context++
	}
	return t.symbol(context)
}

// readSkip reads if the current block has the motion of a different block and no residual.
func (t *tree) readSkip() bool {
	left, above := t.adjacent(t.x, t.y)
	context, at := contextSkip, t.square(t.x, t.y)
	if left && t.skipped[at-1] {
		context++
	}
	if above && t.skipped[at-t.squareColumns] {
		context++
	}
	return t.symbol(context)
}

// readPartition reads the division of the current block.
func (t *tree) readPartition() int {
	if t.symbol(contextPartition) {
		return partWhole
	}
	if t.bits == t.leastBits {
		switch {
		case t.intra:
			return partQuarters
		case t.symbol(contextPartition + 1):
			return partRows
		case t.bits == 3 || t.symbol(contextPartition+2):
			return partColumns
		}
		return partQuarters
	}
	isRow := t.symbol(contextPartition + 1)
	if !t.sps.AmpEnabledFlag || t.symbol(contextPartition+3) {
		if isRow {
			return partRows
		}
		return partColumns
	}
	second := t.coder.Direct()
	if isRow {
		return partRowAbove + second
	}
	return partColumnLeft + second
}

// decodeBlock decodes a coding block.
func (t *tree) decodeBlock() error {
	s := t.slice
	at, squares := t.square(t.x, t.y), t.size/8
	t.intra, t.partition, t.isSkipped, t.isMerged = true, partWhole, false, false
	t.isBypassed = t.pps.TransquantBypassEnabledFlag && t.symbol(contextBypass)
	if t.isBypassed {
		fillSquare(t.keeps, t.squareColumns, at, squares, true)
	}
	if s.kind != sliceI {
		t.isSkipped = t.readSkip()
		fillSquare(t.skipped, t.squareColumns, at, squares, t.isSkipped)
	}

	var err error
	if t.isSkipped {
		t.intra = false
		t.predictBlock(predictionBlock{t.x, t.y, t.size, t.size, 0})
		t.setModes(t.x, t.y, t.size, modeMean)
		t.findEdges(t.x, t.y, t.size)
	} else {
		err = t.decodeCoded()
	}
	if err != nil {
		return err
	}

	if t.pps.CuQPDeltaEnabledFlag && !t.hasDelta {
		t.setQuantizer()
	}
	fillSquare(t.quantizer, t.squareColumns, at, squares, int8(t.currentQuantizer))
	if (t.x+t.size)&t.quantizerMask == 0 && (t.y+t.size)&t.quantizerMask == 0 {
		t.lastQuantizer = t.currentQuantizer
	}
	fillSquare(t.depths, t.squareColumns, at, squares, uint8(t.treeDepth))
	return nil
}

// decodeCoded decodes a coding block that is not skipped.
func (t *tree) decodeCoded() error {
	if t.slice.kind != sliceI {
		t.intra = t.symbol(contextIntra)
	}
	if !t.intra || t.bits == t.leastBits {
		t.partition = t.readPartition()
	}
	hasResidual := true
	if t.intra {
		if t.partition == partWhole && t.hasRawSamples() {
			return t.readRawSamples()
		}
		t.readModes()
	} else {
		t.setModes(t.x, t.y, t.size, modeMean)
		t.predictParts()
		if t.partition != partWhole || !t.isMerged {
			hasResidual = t.symbol(contextResidual)
		}
	}
	if !hasResidual {
		t.findEdges(t.x, t.y, t.size)
		return nil
	}
	return t.transformBlock()
}

// predictParts makes the prediction of all parts of a coding block with motion.
func (t *tree) predictParts() {
	x, y, size, half, quarter := t.x, t.y, t.size, t.size/2, t.size/4
	rows := func(first int) {
		t.predictBlock(predictionBlock{x, y, size, first, 0})
		t.predictBlock(predictionBlock{x, y + first, size, size - first, 1})
	}
	columns := func(first int) {
		t.predictBlock(predictionBlock{x, y, first, size, 0})
		t.predictBlock(predictionBlock{x + first, y, size - first, size, 1})
	}
	switch t.partition {
	case partWhole:
		t.predictBlock(predictionBlock{x, y, size, size, 0})
	case partRows:
		rows(half)
	case partColumns:
		columns(half)
	case partRowAbove:
		rows(quarter)
	case partRowBelow:
		rows(size - quarter)
	case partColumnLeft:
		columns(quarter)
	case partColumnRight:
		columns(size - quarter)
	case partQuarters:
		for i := range 4 {
			t.predictBlock(predictionBlock{x + i&1*half, y + i>>1*half, half, half, i})
		}
	}
}

// predictBlock reads the motion of a prediction block and makes its samples.
//
// Parameters:
//   - b: the block.
func (t *tree) predictBlock(b predictionBlock) {
	var m motion
	if t.isMerged = t.isSkipped || t.symbol(contextMerge); t.isMerged {
		index := 0
		if most := t.slice.candidates; most > 1 && t.symbol(contextMergeIndex) {
			index = 1 + t.countDirect(most-2)
		}
		m = t.mergedMotion(b, index)
	} else {
		m = t.readMotion(&b)
	}
	at, columns := b.y>>2*t.unitColumns+b.x>>2, b.width>>2
	for range b.height >> 2 {
		row := t.picture.motion[at : at+columns]
		for i := range row {
			row[i] = m
		}
		at += t.unitColumns
	}
	t.painter.paintInter(t, &b, &m)
}

// readMotion reads the motion of a prediction block.
//
// Parameters:
//   - b: the block.
func (t *tree) readMotion(b *predictionBlock) (m motion) {
	s := t.slice
	n := t.findNeighbors(b.x, b.y, b.width, b.height)
	m.lists = firstList
	if s.kind == sliceB {
		m.lists = t.readLists(b)
	}
	for list := range 2 {
		if m.lists>>uint(list)&1 == 0 {
			continue
		}
		last := s.counts[list] - 1
		index := t.countSymbols(contextReference, 2, min(last, 2))
		if index == 2 {
			index += t.countDirect(last - 2)
		}
		m.references[list] = int8(index)
		var difference vector
		if list == 0 || m.lists != bothLists || !s.zeroDifference {
			difference = t.readDifference()
		}
		second := t.symbol(contextPredictor)
		m.vectors[list] = t.predictedVector(b, &n, list, int8(index), second).plus(difference)
	}
	return m
}

// readLists reads which lists of references a block uses.
//
// Parameters:
//   - b: the block.
func (t *tree) readLists(b *predictionBlock) uint8 {
	if b.width+b.height != 12 && t.symbol(contextLists+t.treeDepth) {
		return bothLists
	}
	if t.symbol(contextLists + 4) {
		return secondList
	}
	return firstList
}

// readDifference reads the difference of a vector from its prediction.
func (t *tree) readDifference() vector {
	x, y := t.symbol(contextVector), t.symbol(contextVector)
	largeX := x && t.symbol(contextVector+3)
	largeY := y && t.symbol(contextVector+3)
	return vector{t.readComponent(x, largeX), t.readComponent(y, largeY)}
}

// readComponent reads one component of a vector.
//
// Parameters:
//   - nonzero: true if the value is not 0.
//   - large: true if the value is more than 1.
func (t *tree) readComponent(nonzero, large bool) int16 {
	if !nonzero {
		return 0
	}
	v := int32(1)
	if large {
		const most = 32
		n := 1 + t.countDirect(most-1)
		if n == most {
			return 0
		}
		v = 1 << uint(n)
		if n > 16 {
			v += int32(t.coder.Bits(n-16) << 16)
			n = 16
		}
		v += int32(t.coder.Bits(n))
	}
	return int16(t.coder.Sign(v))
}

// setModes keeps the mode of the prediction for the subsequent blocks.
//
// Parameters:
//   - x, y, size: the block in samples of luma.
//   - mode: the mode.
func (t *tree) setModes(x, y, size int, mode uint8) {
	fillSquare(t.modes, t.unitColumns, y>>2*t.unitColumns+x>>2, size/4, mode)
}

// readModes reads the modes of the prediction from adjacent samples.
func (t *tree) readModes() {
	parts, size := 1, t.size
	if t.partition == partQuarters {
		parts, size = 4, size/2
	}
	var likely [4]bool
	for i := range parts {
		likely[i] = t.symbol(contextLikelyMode)
	}
	for i := range parts {
		x, y := t.x+i&1*size, t.y+i>>1*size
		var index int
		if likely[i] {
			index = t.countDirect(2)
		} else {
			index = int(t.coder.Bits(5))
		}
		t.lumaModes[i] = t.findMode(x, y, likely[i], index)
		t.setModes(x, y, size, t.lumaModes[i])
	}
	if t.chroma == 0 {
		return
	}
	if t.chroma != 3 {
		parts = 1
	}
	for i := range parts {
		luma := t.lumaModes[i]
		mode := luma
		if t.usesLuma[i] = !t.symbol(contextChromaMode); !t.usesLuma[i] {
			if mode = chromaModes[t.coder.Bits(2)]; mode == luma {
				mode = 34
			}
		}
		if t.chroma == 2 {
			mode = narrowModes[mode]
		}
		t.chromaModes[i] = mode
	}
}

// chromaModes gives the mode for each code in the stream.
var chromaModes = [4]uint8{modePlane, modeVertical, modeHorizontal, modeMean}

// narrowModes gives the direction in the planes of 4:2:2 for each direction.
var narrowModes = [35]uint8{
	0, 1, 2, 2, 2, 2, 3, 5, 7, 8, 10, 12, 13, 15, 17, 18, 19, 20, 21, 22, 23, 23, 24, 24, 25, 25, 26, 27, 27, 28, 28, 29, 29, 30, 31,
}

// findMode finds a mode from the code in the stream and the modes of the adjacent blocks.
//
// Parameters:
//   - x, y: the position of the block.
//   - likely: true if the mode is one of the three modes with the highest probability.
//   - index: the number of the mode in the list of the likely modes or of the other modes.
func (t *tree) findMode(x, y int, likely bool, index int) uint8 {
	hasLeft, _ := t.adjacent(x, y)
	left, above := uint8(modeMean), uint8(modeMean)
	at := y>>2*t.unitColumns + x>>2
	if hasLeft {
		left = t.modes[at-1]
	}
	if y&(1<<t.blockBits-1) != 0 {
		above = t.modes[at-t.unitColumns]
	}
	var modes [3]uint8
	switch {
	case left == above && left < 2:
		modes = [3]uint8{modePlane, modeMean, modeVertical}
	case left == above:
		modes = [3]uint8{left, 2 + (left+29)&31, 2 + (left-1)&31}
	default:
		modes = [3]uint8{left, above, modeVertical}
		if left != modePlane && above != modePlane {
			modes[2] = modePlane
		} else if left != modeMean && above != modeMean {
			modes[2] = modeMean
		}
	}
	if likely {
		return modes[index]
	}
	if modes[0] > modes[1] {
		modes[0], modes[1] = modes[1], modes[0]
	}
	if modes[0] > modes[2] {
		modes[0], modes[2] = modes[2], modes[0]
	}
	if modes[1] > modes[2] {
		modes[1], modes[2] = modes[2], modes[1]
	}
	mode := uint8(index)
	for _, other := range modes {
		if mode >= other {
			mode++
		}
	}
	return mode
}

// hasRawSamples reads if the stream has the samples of the current block without compression.
func (t *tree) hasRawSamples() bool {
	if !t.sps.PCMEnabledFlag {
		return false
	}
	least := t.sps.Log2MinPCMLumaCodingBlockSizeMinus3 + 3
	most := least + t.sps.Log2DiffMaxMinPCMLumaCodingBlockSize
	return int(t.bits) >= least && int(t.bits) <= most && t.coder.End()
}

// readRawSamples reads the samples of a block without compression.
func (t *tree) readRawSamples() error {
	t.setModes(t.x, t.y, t.size, modeMean)
	depths := [3]int{t.sps.PCMSampleBitDepthLumaMinus1 + 1}
	depths[1] = t.sps.PCMSampleBitDepthChromaMinus1 + 1
	depths[2] = depths[1]
	total := 0
	for plane := range t.planes {
		total += t.size >> t.shiftX[plane] * (t.size >> t.shiftY[plane]) * depths[plane]
	}
	t.findEdges(t.x, t.y, t.size)
	data, ok := t.coder.Skip((total + 7) >> 3)
	if t.sps.PCMLoopFilterDisabledFlag {
		fillSquare(t.keeps, t.squareColumns, t.square(t.x, t.y), t.size/8, true)
	}
	if data == nil {
		return invalid("size of a block without compression")
	}
	r := bitio.NewReader(data)
	t.painter.paintRaw(t, &r, &depths)
	if !ok {
		return invalid("data after a block without compression")
	}
	return nil
}

// setQuantizer calculates the quantizer of a group from those of the adjacent groups.
func (t *tree) setQuantizer() {
	x, y := t.x&^t.quantizerMask, t.y&^t.quantizerMask
	predicted := t.lastQuantizer
	if t.firstGroup || x == 0 && y == 0 {
		t.firstGroup = !t.hasDelta
		predicted = t.slice.quantizer
	}
	// Only the groups in the same coding tree block are available.
	left, above := predicted, predicted
	mask := 1<<t.blockBits - 1
	at := t.square(x, y)
	if x&mask != 0 {
		left = int(t.quantizer[at-1])
	}
	if y&mask != 0 {
		above = int(t.quantizer[at-t.squareColumns])
	}
	q := (left + above + 1) >> 1
	if t.quantizerDelta != 0 {
		count := 52 + t.depthOffset
		q = (q+t.quantizerDelta+52+2*t.depthOffset)%count - t.depthOffset
	}
	t.currentQuantizer = q
}
