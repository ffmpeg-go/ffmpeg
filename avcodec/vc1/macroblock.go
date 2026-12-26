// Macroblocks of VC-1
// Copyright (c) 2011 Mashiat Sarker Shakkhar
// Copyright (c) 2006-2007 Konstantin Shishkov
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

// Ported to Go from libavcodec/vc1_block.c in FFmpeg 9.1.

package vc1

import (
	"github.com/avsuite-go/ffmpeg/avcodec/intrax8"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// firstOverlapQuantizer is the smallest quantizer for which the decoder always makes the edges of intra blocks smooth.
const firstOverlapQuantizer = 9

// result tells what happened with a macroblock.
type result uint8

// These are the values of [result].
const (
	resultComplete result = iota
	resultDamaged         // The macroblock is damaged. The decoder still filters it.
	resultAbsent          // The slice ends before the macroblock.
)

// macroblock is the state of the macroblock that the decoder reads.
type macroblock struct {
	x, y         int
	position     int    // The index in the tables for macroblocks.
	blockAt      [6]int // The indexes of the blocks in the tables for blocks.
	blockStrides [6]int // The distances between two rows of blocks in the tables.
	isFirstRow   bool   // The macroblock is in the first row of the slice.

	predictsEdges bool
	vectors       [2][4]point // The vectors for the two directions.
	toBottom      [2]bool     // For fields, the vectors point to the field with the bottom rows.
}

// goTo selects a macroblock.
//
// Parameters:
//   - x, y: the position.
func (d *decoder) goTo(x, y int) {
	d.x, d.y, d.position, d.isFirstRow = x, y, y*d.mbStride+x, y == d.startRow
	for n := range 6 {
		d.blockAt[n] = d.blockIndex(x, y, n)
	}
}

// selectTables selects the codes for the coefficients.
//
// Parameters:
//   - lumaTable: the number in the header for the luma of intra blocks.
func (d *decoder) selectTables(lumaTable int) {
	set := func(table int) int {
		switch {
		case table == 1:
			return highMotionSet
		case table == 2:
			return middleRateSet
		case d.quantizerIndex <= 8:
			return highRateSet
		}
		return lowMotionSet
	}
	d.intraTable = &d.codes.coefficients[set(lumaTable)]
	d.interTable = &d.codes.coefficients[set(d.chromaTable)+1]
}

// decodeSlice decodes the rows of macroblocks from startRow to endRow.
func (d *decoder) decodeSlice() {
	d.r.levelBits, d.r.hasFineLevels = 0, d.quantizer < 8 || d.changesQuantizer
	d.writesUnsigned, d.interOrders = false, d.scan.shapes
	if d.coding != progressive {
		d.interOrders = interlacedShapes
	}
	switch {
	case d.isX8:
		d.decodeX8()
	case d.isIntra():
		d.decodeIntraSlice()
	case d.isSkipped:
		d.repeatRows()
	case d.kind == avutil.PictureP:
		d.decodeForwardSlice()
	default:
		d.decodeBackwardSlice()
	}
}

// decodeRows decodes the macroblocks of a slice.
//
// Parameters:
//   - decode: decodes the selected macroblock.
//   - filter: the filter for the edges, or nil.
//   - stores: true if the intra blocks are in the memory for coefficients until the edges are smooth.
func (d *decoder) decodeRows(decode func() result, filter *edgeFilter, stores bool) {
	if !d.hasFilter {
		filter = nil
	}
	writeBehind := 1
	if d.coding == interlacedFrame {
		writeBehind = 0 // In these pictures, only the edges between columns become smooth.
	}
	// endRow does the work after a row, or after the part of a row before an error.
	endRow := func(written, filtered int) {
		if stores {
			d.trail(writeBehind, 1, written, (*decoder).writeBlocks)
		}
		if filter != nil {
			d.filterEdges(filter, filtered)
		}
	}
	for y := d.startRow; y < d.endRow; y++ {
		for x := range d.mbWidth {
			d.goTo(x, y)
			if !d.isFirstRow {
				d.information[d.position] = d.information[d.position-d.mbStride] // A damaged macroblock keeps these.
			}
			r := decode()
			if r == resultComplete && d.r.Left() >= 0 {
				continue
			}
			written, filtered := x, x
			if r == resultComplete {
				written++
			}
			if r != resultAbsent {
				filtered++
			}
			endRow(written, filtered)
			d.addSlice(x, y, true)
			return
		}
		endRow(d.mbWidth, d.mbWidth)
	}
	if d.coding == twoFields {
		d.status.AddSlice(2*d.startRow*d.mbWidth, 2*d.endRow*d.mbWidth-1, false)
		return
	}
	d.addSlice(d.mbWidth-1, d.endRow-1, false)
}

// addSlice stores which macroblocks of the slice are correct.
//
// Parameters:
//   - x, y: the last macroblock.
//   - failed: true if the slice has an error there.
func (d *decoder) addSlice(x, y int, failed bool) {
	d.status.AddSlice(d.startRow*d.mbWidth, y*d.mbWidth+x, failed)
}

// decodeX8 decodes a picture with the codec of the package intrax8.
func (d *decoder) decodeX8() {
	offset := d.quantizer
	if d.isUniform {
		offset = 0
	}
	multiplier := 2 * d.quantizer
	if d.hasHalfStep {
		multiplier++
	}
	last := d.x8.Decode(&d.r.Reader, &intrax8.Picture{
		Planes: &d.current.planes, Multiplier: multiplier, Offset: offset, Filters: d.hasFilter,
	})
	d.status.AddSlice(0, last, false)
}

// repeatRows copies the rows of the slice from the previous picture.
func (d *decoder) repeatRows() {
	if d.previous == nil {
		return
	}
	d.addSlice(d.mbWidth-1, d.endRow-1, false)
	for i, p := range d.current.planes {
		size := 8
		if i == 0 {
			size = 16
		}
		first, last := d.startRow*size*p.Stride, min(d.endRow*size*p.Stride, len(p.Pix))
		copy(p.Pix[first:last], d.previous.planes[i].Pix[first:last])
	}
}

// decodeIntraSlice decodes a slice of an intra picture.
func (d *decoder) decodeIntraSlice() {
	d.selectTables(d.lumaTable)
	if d.profile != profileAdvanced {
		d.intraKind = intraOld
		d.writesUnsigned = !d.hasOverlap || d.quantizer < firstOverlapQuantizer
		d.decodeRows(d.decodeOldIntra, &intraFilter, true)
		return
	}
	if d.r.Left() <= 1 {
		return
	}
	d.intraKind = intraOnly
	if d.startRow > 0 {
		// The prediction of the coded blocks starts again.
		at := d.blockIndex(0, d.startRow, 0) - d.blockStride
		clear(d.isCodedBlock[at-1 : at+2*d.mbWidth])
	}
	d.decodeRows(d.decodeIntra, &intraFilter, true)
}

// predictCoded returns the flag that tells if an intra block has more coefficients than the first one.
//
// Parameters:
//   - n: the index of the block in the macroblock.
//   - pattern: the flags in the bitstream.
func (d *decoder) predictCoded(n int, pattern int32) bool {
	isCoded := pattern>>(5-n)&1 != 0
	if n > 3 {
		return isCoded
	}
	at, coded := d.blockAt[n], d.isCodedBlock
	prediction := coded[at-1]
	if coded[at-1-d.blockStride] == coded[at-d.blockStride] {
		coded[at] = isCoded != prediction
	} else {
		coded[at] = isCoded != coded[at-d.blockStride]
	}
	return coded[at]
}

// decodeOldIntra decodes a macroblock of an intra picture of the simple and main profiles.
func (d *decoder) decodeOldIntra() result {
	r, c := &d.r, d.coefficientsAt(d.x, d.y)
	d.quantizers[d.position] = int8(d.quantizer)
	d.current.isIntra[d.y*d.mbWidth+d.x] = true // As in FFmpeg, the position is not correct. This has an effect on the concealment.
	pattern := r.VLC(d.codes.intraPattern)      // All blocks are coded if the code is not correct.
	d.predictsEdges = r.Flag()
	for n, at := range d.blockAt {
		d.isIntraBlock[at] = true
		near := neighbors{above: !d.isFirstRow || n == 2 || n == 3, left: d.x > 0 || n == 1 || n == 3}
		b := c.block(n)
		d.readIntra(b, n, d.predictCoded(n, pattern), d.quantizer, near)
		d.transforms.whole(b)
	}
	center := int16(64)
	if !d.writesUnsigned {
		d.overlapIntra()
		center = 0
	}
	if d.isReducedRange {
		for i, v := range c {
			c[i] = (v - center) * 2
		}
	}
	return resultComplete
}

// decodeIntra decodes a macroblock of an intra picture of the advanced profile.
func (d *decoder) decodeIntra() result {
	r, c := &d.r, d.coefficientsAt(d.x, d.y)
	d.current.isIntra[d.position+d.halfMacroblocks] = true
	d.readRaw(&d.fieldBlocks)
	if r.Left() <= 1 {
		return resultAbsent
	}
	pattern := r.VLC(d.codes.intraPattern) // All blocks are coded if the code is not correct.
	d.predictsEdges = d.predictsRows.at(&r.Reader, d.position)
	if d.overlap == overlapSelected {
		d.readRaw(&d.smoothEdges)
	}
	quantizer := d.readQuantizer()
	d.quantizers[d.position] = int8(quantizer)
	for n, at := range d.blockAt {
		d.isIntraBlock[at] = true
		near := neighbors{above: !d.isFirstRow || n == 2 || n == 3, left: d.x > 0 || n == 1 || n == 3}
		b := c.block(n)
		d.readIntra(b, n, d.predictCoded(n, pattern), quantizer, near)
		d.transforms.whole(b)
	}
	if d.hasOverlap && (d.quantizer >= firstOverlapQuantizer || d.overlap != overlapNone) {
		d.overlapIntra()
	}
	return resultComplete
}

// readRaw reads a flag of the macroblock, if the header does not have the flags of the plane.
//
// Parameters:
//   - p: the plane.
func (d *decoder) readRaw(p *plane) {
	if p.isRaw {
		p.bits[d.position] = uint8(d.r.Bit())
	}
}

// readQuantizer returns the quantizer of the macroblock. It is negative for a quantizer without a half step.
func (d *decoder) readQuantizer() int {
	const explicit, most = 7, 31
	if !d.changesQuantizer {
		return d.quantizer
	}
	quantizer, edges := d.quantizer, 0
	switch d.changeProfile {
	case changeAll:
		if d.hasTwoLevels {
			if d.r.Flag() {
				quantizer = -d.otherQuantizer
			}
		} else if difference := int(d.r.Bits(3)); difference != explicit {
			quantizer = -d.quantizer - difference
		} else {
			quantizer = -int(d.r.Bits(5))
		}
	case changeOneEdge:
		edges = 1 << d.changeEdge
	case changeTwoEdges:
		edges = 3 << d.changeEdge % 15
	case changeFourEdges:
		edges = 15
	}
	height := d.mbHeight
	if d.coding == twoFields {
		height >>= 1
	}
	for i, isEdge := range [4]bool{d.x == 0, d.y == 0, d.x == d.mbWidth-1, d.y == height-1} {
		if isEdge && edges>>i&1 != 0 {
			quantizer = -d.otherQuantizer
		}
	}
	if quantizer == 0 || absolute(quantizer) > most {
		return 1
	}
	return quantizer
}

// decodeForwardSlice decodes a slice of a P-picture.
func (d *decoder) decodeForwardSlice() {
	d.selectTables(d.chromaTable)
	d.intraKind = intraMixed
	decode, filter := d.decodeForward, &interFilter
	mustCheck := d.skipped.isRaw
	switch d.coding {
	case twoFields:
		decode, mustCheck = d.decodeForwardField, true
	case interlacedFrame:
		decode, filter = d.decodeForwardFrame, &frameFilter
	default:
		mustCheck = mustCheck || d.fourVectors.isRaw
	}
	d.decodeRows(func() result {
		if mustCheck && d.r.Left() < 1 {
			return resultAbsent
		}
		if !decode() {
			return resultDamaged
		}
		if d.hasOverlap && d.quantizer >= firstOverlapQuantizer {
			d.overlapInter()
		}
		return resultComplete
	}, filter, true)
}

// decodeBackwardSlice decodes a slice of a B-picture.
func (d *decoder) decodeBackwardSlice() {
	d.selectTables(d.chromaTable)
	d.intraKind = intraMixed
	decode, filter := d.decodeBackward, &intraFilter
	mustCheck := d.skipped.isRaw || d.direct.isRaw
	switch d.coding {
	case twoFields:
		decode, filter, mustCheck = d.decodeBackwardField, &fieldFilter, true
	case interlacedFrame:
		decode, filter = d.decodeBackwardFrame, &frameFilter
	}
	d.decodeRows(func() result {
		if mustCheck && d.r.Left() < 1 {
			return resultAbsent
		}
		decode() // As in FFmpeg, a damaged macroblock is not the end of the slice.
		return resultComplete
	}, filter, false)
}

// blockPattern tells which blocks of a macroblock have intra prediction, and which blocks have coefficients. Bit 0 is for the first
// block.
type blockPattern struct{ intra, coded uint8 }

// allBlocks is the value of the fields of [blockPattern] for all blocks.
const allBlocks = 0x3F

// newPattern returns the pattern of a macroblock that has only one type of blocks.
//
// Parameters:
//   - isIntra: true for intra blocks.
//   - coded: the flags from the bitstream. The highest bit is for the first block.
func newPattern(isIntra bool, coded int32) (p blockPattern) {
	if isIntra {
		p.intra = allBlocks
	}
	for n := range 6 {
		p.coded |= uint8(coded>>(5-n)&1) << n
	}
	return p
}

// setIntra writes the type of all blocks to the tables, and removes the mean values.
//
// Parameters:
//   - isIntra: true for intra blocks.
func (d *decoder) setIntra(isIntra bool) {
	for _, at := range d.blockAt {
		d.isIntraBlock[at], d.means[at] = isIntra, 0
	}
}

// readPattern reads which blocks have coefficients. All blocks have them if the code is not correct.
func (d *decoder) readPattern() int32 { return d.r.VLC(d.patternVLC) }

// readInterlacedPattern is readPattern for interlaced pictures. The pattern is zero if hasCoefficients is false.
//
// Parameters:
//   - hasCoefficients: true if the macroblock has coefficients.
func (d *decoder) readInterlacedPattern(hasCoefficients bool) int32 {
	if !hasCoefficients {
		return 0
	}
	return d.r.VLC(d.patternVLC) + 1
}

// readBlocks reads the blocks of a macroblock, and adds them to the prediction. It returns false if the data is damaged.
//
// Parameters:
//   - p: tells which blocks to read.
//   - quantizer: the quantizer. It is negative for a quantizer without a half step.
//   - hasSplit: true if a code for the shape of the transforms can be there.
//   - perField: true if the luma blocks have the rows of one field.
func (d *decoder) readBlocks(p blockPattern, quantizer int, hasSplit, perField bool) bool {
	info := &d.information[d.position]
	state := d.newResidue(hasSplit)
	isBackward := d.kind == avutil.PictureB
	c := d.coefficientsAt(d.x, d.y)
	for n, at := range d.blockAt {
		isIntra := p.intra>>n&1 != 0
		d.isIntraBlock[at], d.means[at] = isIntra, 0 // After an error, the subsequent blocks keep their values.
		if !isIntra {
			if p.coded>>n&1 != 0 {
				dst, stride := d.blockTarget(d.x, d.y, n, perField)
				if !d.addDifference(n, &state, quantizer, dst, stride) {
					return false
				}
			}
			continue
		}
		stride := d.blockStrides[n]
		near := neighbors{
			above: (n == 2 || n == 3 || !d.isFirstRow) && d.isIntraBlock[at-stride],
			left:  (n == 1 || n == 3 || d.x > 0) && d.isIntraBlock[at-1],
		}
		b := c.block(n)
		if !d.readIntra(b, n, p.coded>>n&1 != 0, quantizer, near) {
			return false
		}
		d.transforms.whole(b)
		if d.isReducedRange {
			for i := range b {
				b[i] *= 2
			}
		}
		if isBackward {
			dst, stride := d.blockTarget(d.x, d.y, n, perField)
			writeSigned.Best(dst, stride, b)
		}
		state.quarters |= 0xF << (4 * n)
		state.intra |= 1 << n
	}
	info.residue = state
	return true
}

// decodeForward decodes a macroblock of a progressive P-picture. It returns false if the data is damaged.
func (d *decoder) decodeForward() bool {
	r := &d.r.Reader
	hasFour, isSkipped := d.fourVectors.at(r, d.position), d.skipped.at(r, d.position)
	if hasFour {
		return d.decodeFourVectors(isSkipped)
	}
	if isSkipped {
		d.setIntra(false)
		d.quantizers[d.position] = 0
		d.predictVector(0, point{}, true, false, 0)
		d.moveMacroblock(0)
		d.information[d.position].residue = residue{}
		return true
	}
	difference, isIntra, isCoded := d.readDifference()
	d.current.isIntra[d.position] = isIntra
	coded, quantizer := int32(0), d.quantizer
	if isIntra {
		d.information[d.position].chroma = vector{}
		if !isCoded {
			quantizer = d.readQuantizer()
		}
		d.predictsEdges = r.Flag()
	} else {
		d.predictVector(0, difference, true, false, 0)
	}
	if isCoded {
		coded = d.readPattern()
		quantizer = d.readQuantizer()
	}
	d.quantizers[d.position] = int8(quantizer)
	if !isIntra {
		d.moveMacroblock(0)
	}
	return d.readBlocks(newPattern(isIntra, coded), quantizer, !isIntra && isCoded, false)
}

// decodeFourVectors decodes a macroblock with four vectors. It returns false if the data is damaged.
//
// Parameters:
//   - isSkipped: true if the macroblock has no data.
func (d *decoder) decodeFourVectors(isSkipped bool) bool {
	info := &d.information[d.position]
	coded := int32(0)
	if isSkipped {
		d.setIntra(false)
		d.quantizers[d.position] = 0
	} else {
		coded = d.readPattern()
	}
	var p blockPattern
	intra := 0
	for n, at := range d.blockAt[:4] {
		var difference point
		isIntra, isCoded := false, false
		if coded>>(5-n)&1 != 0 {
			difference, isIntra, isCoded = d.readDifference()
		}
		d.means[at] = 0
		if isIntra {
			d.vectors[0][n] = point{}
			intra++
			p.intra |= 1 << n
		} else {
			d.predictVector(n, difference, false, false, 0)
			d.moveBlock(n, 0, false)
		}
		if isCoded {
			p.coded |= 1 << n
		}
		d.isIntraBlock[at] = isIntra
	}
	d.moveChromaBlocks(0)
	p.coded |= uint8(coded>>1&1)<<4 | uint8(coded&1)<<5
	if intra >= 3 {
		p.intra |= 0x30
	}
	for n := 4; n < 6; n++ {
		d.means[d.blockAt[n]], d.isIntraBlock[d.blockAt[n]] = 0, intra >= 3
	}
	hasDifference := p.coded&^p.intra != 0
	if intra == 0 && !hasDifference {
		info.residue = residue{}
		return true
	}
	quantizer := d.readQuantizer()
	d.quantizers[d.position] = int8(quantizer)
	d.predictsEdges = false
	for n, at := range d.blockAt {
		if p.intra>>n&1 != 0 && ((!d.isFirstRow || n == 2 || n == 3) && d.isIntraBlock[at-d.blockStrides[n]] ||
			(d.x > 0 || n == 1 || n == 3) && d.isIntraBlock[at-1]) {
			d.predictsEdges = d.r.Flag()
			break
		}
	}
	return d.readBlocks(p, quantizer, hasDifference, false)
}

// readIntraMacroblock reads an intra macroblock of an interlaced picture. It returns false if the data is damaged.
//
// Parameters:
//   - isFrame: true for an interlaced frame, and false for a field.
//   - isCoded: for a field, true if the macroblock has coefficients.
func (d *decoder) readIntraMacroblock(isFrame, isCoded bool) bool {
	r := &d.r
	info := &d.information[d.position]
	info.intra = allBlocks
	d.current.isIntra[d.position+d.halfMacroblocks] = true
	coded, quantizer, perField := int32(0), 0, false
	if isFrame {
		perField = r.Flag()
		d.setFieldBlocks(perField)
		coded = d.readInterlacedPattern(r.Flag())
		d.predictsEdges = r.Flag()
		quantizer = d.readQuantizer()
	} else {
		quantizer = d.readQuantizer()
		d.predictsEdges = r.Flag()
		coded = d.readInterlacedPattern(isCoded)
	}
	d.quantizers[d.position] = int8(quantizer)
	return d.readBlocks(newPattern(true, coded), quantizer, false, perField)
}

// setFieldBlocks stores if the blocks of the macroblock have the rows of one field.
//
// Parameters:
//   - perField: true if the blocks have the rows of one field.
func (d *decoder) setFieldBlocks(perField bool) {
	d.fieldBlocks.bits[d.position] = 0
	if perField {
		d.fieldBlocks.bits[d.position] = 1
	}
}

// setFieldVectors stores if the macroblock has separate vectors for the fields.
//
// Parameters:
//   - perField: true if the macroblock has separate vectors.
func (d *decoder) setFieldVectors(perField bool) {
	for _, at := range d.blockAt[:4] {
		d.hasFieldVector[at] = perField
	}
}

// startInter prepares the tables for an interlaced macroblock without intra prediction.
func (d *decoder) startInter() {
	d.information[d.position].intra = 0
	d.setIntra(false)
}

// readDifferences reads the coefficients of an interlaced macroblock after its vectors. It returns false if the data is damaged.
//
// Parameters:
//   - coded: refer to newPattern.
//   - perField: true if the luma blocks have the rows of one field.
func (d *decoder) readDifferences(coded int32, perField bool) bool {
	quantizer := d.quantizer
	if coded != 0 {
		quantizer = d.readQuantizer()
	}
	d.quantizers[d.position] = int8(quantizer)
	return d.readBlocks(newPattern(false, coded), quantizer, coded != 0, perField)
}

// readOptional reads the difference to a predicted vector if a flag is set.
//
// Parameters:
//   - isPresent: the flag. The difference is zero if this is false.
func (d *decoder) readOptional(isPresent bool) (difference point, isOther bool) {
	if !isPresent {
		return point{}, false
	}
	return d.readFieldDifference()
}

// decodeForwardField decodes a macroblock in a field of a P-picture. It returns false if the data is damaged.
func (d *decoder) decodeForwardField() bool {
	mode := d.r.VLC(d.modeVLC)
	if mode <= 1 {
		return d.readIntraMacroblock(false, mode&1 != 0)
	}
	d.startInter()
	hasCoefficients := mode&1 != 0
	if mode <= 5 {
		difference, isOther := d.readOptional(mode&1 != 0)
		d.predictVector(0, difference, true, isOther, 0)
		d.moveMacroblock(0)
		hasCoefficients = mode&2 == 0
	} else {
		pattern := d.r.VLC(d.fourPatternVLC)
		for n := range 4 {
			difference, isOther := d.readOptional(pattern>>(3-n)&1 != 0)
			d.predictVector(n, difference, false, isOther, 0)
			d.moveBlock(n, 0, false)
		}
		d.moveChromaBlocks(0)
	}
	return d.readDifferences(d.readInterlacedPattern(hasCoefficients), false)
}

// decodeForwardFrame decodes a macroblock of an interlaced P-frame. It returns false if the data is damaged.
func (d *decoder) decodeForwardFrame() bool {
	if d.skipped.at(&d.r.Reader, d.position) {
		d.startInter()
		d.quantizers[d.position] = 0
		d.setFieldVectors(false)
		d.predictFrameVector(0, point{}, spanMacroblock, 0)
		d.moveMacroblock(0)
		d.setFieldBlocks(false)
		d.information[d.position].residue = residue{}
		return true
	}
	hasFour := 0
	if d.hasFourVectors {
		hasFour = 1
	}
	mode := &frameModes[hasFour][max(d.r.VLC(d.modeVLC), 0)]
	if mode.vectors == noVectors {
		return d.readIntraMacroblock(true, false)
	}
	d.setFieldVectors(mode.vectors == twoFieldVectors || mode.vectors == fourFieldVectors)
	coded := d.readInterlacedPattern(mode.hasCoefficients)
	pattern := int32(0)
	switch mode.vectors {
	case twoFieldVectors:
		pattern = d.r.VLC(d.twoPatternVLC)
	case fourVectors, fourFieldVectors:
		pattern = d.r.VLC(d.fourPatternVLC)
	}
	d.startInter()
	d.setFieldBlocks(mode.hasFieldBlocks)
	switch mode.vectors {
	case oneVector:
		difference, _ := d.readOptional(mode.hasDifference)
		d.predictFrameVector(0, difference, spanMacroblock, 0)
		d.moveMacroblock(0)
	case twoFieldVectors:
		for field := range 2 {
			difference, _ := d.readOptional(pattern>>(1-field)&1 != 0)
			d.predictFrameVector(2*field, difference, spanField, 0)
			d.moveBlock(2*field, 0, false)
			d.moveBlock(2*field+1, 0, false)
		}
		d.moveFrameChroma(0, 0, false)
	default:
		for n := range 4 {
			difference, _ := d.readOptional(pattern>>(3-n)&1 != 0)
			d.predictFrameVector(n, difference, spanBlock, 0)
			d.moveBlock(n, 0, false)
		}
		d.moveFrameChroma(0, 0, false)
	}
	return d.readDifferences(coded, mode.hasFieldBlocks)
}

// readDirections reads which references a macroblock of a progressive B-picture or of an interlaced B-frame has.
func (d *decoder) readDirections() directions {
	const middle = 128
	nearest, other := forward, backward
	if d.timeFraction >= middle {
		nearest, other = backward, forward
	}
	switch readTernary(&d.r.Reader) {
	case 0:
		return nearest
	case 1:
		return other
	}
	return interpolated
}

// moveBetween predicts a macroblock with one vector for each reference.
//
// Parameters:
//   - kind: the references.
func (d *decoder) moveBetween(kind directions) {
	d.moveMacroblock(kind.index())
	if kind == direct || kind == interpolated {
		d.addNext()
	}
}

// decodeBackward decodes a macroblock of a progressive B-picture. It returns false if the data is damaged.
func (d *decoder) decodeBackward() bool {
	r := &d.r.Reader
	isDirect, isSkipped := d.direct.at(r, d.position), d.skipped.at(r, d.position)
	d.quantizers[d.position] = 0
	var differences [2]point
	kind, isIntra, isCoded := backward, false, false
	if isDirect {
		kind = direct
	} else {
		if !isSkipped {
			differences[0], isIntra, isCoded = d.readDifference()
			differences[1] = differences[0]
		}
		if !isIntra {
			if kind = d.readDirections(); kind == interpolated {
				differences[0] = point{}
			}
		}
	}
	d.setIntra(isIntra)
	if isCoded && kind == interpolated {
		if differences[0], isIntra, isCoded = d.readDifference(); isIntra && !isCoded {
			// This occurs in damaged data only. As in FFmpeg, the vectors of the previous macroblock apply.
			d.current.vectors[0][d.blockAt[0]] = point{}.vector()
			d.current.vectors[1][d.blockAt[0]] = point{}.vector()
			d.moveBetween(kind)
			return true
		}
	}
	if !isIntra {
		d.predictBackwardVectors(differences, kind)
		d.moveBetween(kind)
		if !isDirect && !isCoded || isSkipped {
			return true
		}
	}
	coded, quantizer := int32(0), 0
	if isIntra && !isCoded {
		quantizer = d.readQuantizer()
		d.predictsEdges = r.Flag()
	} else {
		if isIntra {
			d.predictsEdges = r.Flag()
		}
		coded = d.readPattern()
		quantizer = d.readQuantizer()
	}
	d.quantizers[d.position] = int8(quantizer)
	return d.readBlocks(newPattern(isIntra, coded), quantizer, !isIntra, false)
}

// decodeBackwardField decodes a macroblock in a field of a B-picture. It returns false if the data is damaged.
func (d *decoder) decodeBackwardField() bool {
	r := &d.r.Reader
	mode := r.VLC(d.modeVLC)
	if mode <= 1 {
		return d.readIntraMacroblock(false, mode&1 != 0)
	}
	d.startInter()
	kind := backward
	if d.forward.at(r, d.position) {
		kind = forward
	}
	var differences [2]point
	var isOther [2]bool
	hasCoefficients := mode&1 != 0
	if mode <= 5 {
		hasSecond := false
		if kind == backward {
			switch readTernary(r) {
			case 1:
				kind = direct
			case 2:
				kind, hasSecond = interpolated, r.Flag()
			}
		}
		if kind == direct {
			if !d.next.hasFields {
				return false // The next picture has no vectors for fields.
			}
		} else {
			differences[kind.index()], isOther[kind.index()] = d.readOptional(mode&1 != 0)
		}
		if hasSecond {
			differences[1], isOther[1] = d.readFieldDifference()
		}
		d.predictFieldVectors(0, differences, isOther, true, kind)
		d.moveBetween(kind)
		hasCoefficients = mode&2 == 0
	} else {
		pattern, direction := r.VLC(d.fourPatternVLC), kind.index()
		for n := range 4 {
			differences[direction], isOther[direction] = d.readOptional(pattern>>(3-n)&1 != 0)
			d.predictFieldVectors(n, differences, isOther, false, kind)
			d.moveBlock(n, direction, false)
		}
		d.moveChromaBlocks(direction)
	}
	return d.readDifferences(d.readInterlacedPattern(hasCoefficients), false)
}

// repeatVectors writes the vectors of two adjacent blocks to all blocks of the macroblock.
//
// Parameters:
//   - direction: 0 for the previous picture, and 1 for the next one.
//   - from: the index of the first block, 0 or 2.
func (d *decoder) repeatVectors(direction, from int) {
	for i := range 2 {
		v := d.current.vectors[direction][d.blockAt[from+i]].point()
		d.storeVector(i, direction, v, false)
		d.storeVector(i+2, direction, v, false)
	}
}

// scaleFrameVectors calculates the vectors of a macroblock in an interlaced B-frame from the next picture.
//
// Parameters:
//   - perField: true if the macroblock has separate vectors for the fields.
func (d *decoder) scaleFrameVectors(perField bool) {
	for direction := range 2 {
		for n := range 4 {
			from := 0
			if perField {
				from = n & 2
			}
			d.storeVector(n, direction, d.scaleDirect(d.next.vectors[1][d.blockAt[from]], direction), false)
		}
	}
}

// decodeBackwardFrame decodes a macroblock of an interlaced B-frame. It returns false if the data is damaged.
func (d *decoder) decodeBackwardFrame() bool {
	r := &d.r.Reader
	isSkipped, mode := d.skipped.at(r, d.position), &frameModes[0][0]
	if !isSkipped {
		mode = &frameModes[0][max(r.VLC(d.modeVLC), 0)]
		d.setFieldVectors(mode.vectors == twoFieldVectors)
	}
	if mode.vectors == noVectors {
		return d.readIntraMacroblock(true, false)
	}
	perField := mode.vectors == twoFieldVectors
	kind, isSwitched := direct, false
	if d.direct.at(r, d.position) {
		d.scaleFrameVectors(perField)
	} else {
		kind = d.readDirections()
		isSwitched = perField && kind != interpolated && r.Flag()
	}
	d.startInter()
	d.setFieldBlocks(!isSkipped && mode.hasFieldBlocks)
	if isSkipped {
		d.quantizers[d.position] = 0
		d.setFieldVectors(false)
		d.predictFrameMacroblock(kind, 0)
		d.moveBetween(kind)
		d.information[d.position].residue = residue{}
		return true
	}
	coded := d.readInterlacedPattern(mode.hasCoefficients)
	pattern := int32(0)
	switch {
	case kind == direct:
	case kind == interpolated && perField:
		pattern = r.VLC(d.fourPatternVLC)
	case kind == interpolated || perField:
		pattern = r.VLC(d.twoPatternVLC)
	case mode.hasDifference:
		pattern = 1
	}
	if perField {
		d.moveFrameFields(kind, pattern, isSwitched)
	} else {
		d.predictFrameMacroblock(kind, pattern)
		d.moveBetween(kind)
	}
	return d.readDifferences(coded, mode.hasFieldBlocks)
}

// predictFrameMacroblock calculates the vectors of a macroblock in an interlaced B-frame that has one vector for each direction.
//
// Parameters:
//   - kind: the references.
//   - pattern: tells which differences are in the bitstream.
func (d *decoder) predictFrameMacroblock(kind directions, pattern int32) {
	switch kind {
	case direct:
	case interpolated:
		for direction := range 2 {
			difference, _ := d.readOptional(pattern>>(1-direction)&1 != 0)
			d.predictFrameVector(0, difference, spanMacroblock, direction)
		}
	default:
		direction := kind.index()
		difference, _ := d.readOptional(pattern != 0)
		d.predictFrameVector(0, difference, spanMacroblock, direction)
		// The other direction gets its prediction for the subsequent macroblocks.
		d.setFieldVectors(true)
		d.predictFrameVector(0, point{}, spanField, 1-direction)
		d.repeatVectors(1-direction, 0)
	}
}

// moveFrameFields calculates the vectors of a macroblock in an interlaced B-frame that has separate vectors for the fields, and
// predicts the macroblock.
//
// Parameters:
//   - kind: the references.
//   - pattern: tells which differences are in the bitstream.
//   - isSwitched: true if the bottom field uses the other reference.
func (d *decoder) moveFrameFields(kind directions, pattern int32, isSwitched bool) {
	if kind == direct || kind == interpolated {
		if kind == interpolated {
			for n := range 4 {
				difference, _ := d.readOptional(pattern>>(3-n)&1 != 0)
				d.predictFrameVector(n&2, difference, spanField, n&1)
			}
		}
		for direction := range 2 {
			for n := range 4 {
				d.moveBlock(n, direction, direction == 1)
			}
			d.moveFrameChroma(direction, direction, direction == 1)
		}
		return
	}
	upper := kind.index()
	lower := upper
	if isSwitched {
		lower = 1 - upper
	}
	difference, _ := d.readOptional(pattern&2 != 0)
	d.predictFrameVector(0, difference, spanField, upper)
	difference, _ = d.readOptional(pattern&1 != 0)
	d.predictFrameVector(2, difference, spanField, lower)
	if isSwitched {
		d.repeatVectors(upper, 0)
		d.repeatVectors(lower, 2)
	} else {
		d.predictFrameVector(0, point{}, spanField, 1-upper)
		d.predictFrameVector(2, point{}, spanField, 1-upper)
	}
	for n := range 4 {
		d.moveBlock(n, [2]int{upper, lower}[n>>1], false)
	}
	d.moveFrameChroma(upper, lower, false)
}
