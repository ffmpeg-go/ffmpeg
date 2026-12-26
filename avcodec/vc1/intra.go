// Intra blocks of VC-1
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
	"github.com/avsuite-go/ffmpeg/avcodec/blocks"
	"github.com/avsuite-go/ffmpeg/avcodec/mpegtables"
)

// edgeValues has the first coefficients of the row and of the column of an intra block, before the quantizer. The first eight are
// for the prediction of the block to the right, and the others for the block below. The first value of each part is not in use.
type edgeValues [16]int16

// scanTables has the sequences of the coefficients. The transforms of this format have the rows and the columns exchanged, thus the
// sequences are different from the ones of the older codecs.
type scanTables struct {
	inter, intra, wide, tall [64]uint8
	shapes                   [shapeCount][]uint8 // The sequences for the shapes of the blocks without intra prediction.

	// The position of the coefficient k of the first row and column is k<<rowShift and k<<columnShift.
	rowShift, columnShift uint
}

// newScanTables returns the sequences.
//
// Parameters:
//   - isTransposed: true for the transforms of this format, and false for the ones of the older codecs.
//   - isAdvanced: true for the advanced profile.
func newScanTables(isTransposed, isAdvanced bool) *scanTables {
	t := &scanTables{
		inter: mpegtables.WMVInterOrder, intra: mpegtables.WMVIntraOrder,
		wide: mpegtables.WMVHorizontalOrder, tall: mpegtables.WMVVerticalOrder,
		rowShift: 3,
	}
	if isTransposed {
		t.rowShift, t.columnShift = 0, 3
		for _, order := range []*[64]uint8{&t.inter, &t.intra, &t.wide, &t.tall} {
			for i, position := range order {
				order[i] = position>>3 | position&7<<3
			}
		}
	}
	t.shapes = [shapeCount][]uint8{t.inter[:], mpegtables.WideOrder[:32], mpegtables.TallOrder[:32], smallOrder[:]}
	if isAdvanced {
		t.shapes[shape8x4], t.shapes[shape4x8] = wideOrder[:], tallOrder[:]
	}
	return t
}

// interlacedShapes has the sequences for interlaced pictures. Refer to scanTables.
var interlacedShapes = [shapeCount][]uint8{
	interlacedOrder[:], interlacedWideOrder[:], interlacedTallOrder[:], interlacedSmallOrder[:],
}

// neighbors tells which of the adjacent blocks can predict a block.
type neighbors struct{ above, left bool }

// readMean reads the difference to the predicted mean value of an intra block.
//
// Parameters:
//   - n: the index of the block in the macroblock.
//   - quantizer: the absolute value of the quantizer.
func (d *decoder) readMean(n, quantizer int) int {
	const escape = 119
	difference := int(d.r.VLC(d.codes.means[d.meanTable][n>>2]))
	if difference == 0 {
		return 0
	}
	// The two smallest quantizers have more precision.
	extra := 0
	if quantizer <= 2 {
		extra = 3 - quantizer
	}
	if difference == escape {
		difference = int(d.r.Bits(8 + extra))
	} else if extra > 0 {
		difference = difference<<extra + int(d.r.Bits(extra)) - (1<<extra - 1)
	}
	if d.r.Flag() {
		return -difference
	}
	return difference
}

// absolute returns the absolute value of a number.
//
// Parameters:
//   - v: the number.
func absolute(v int) int { return max(v, -v) }

// predictFirstMean predicts the mean value of a block in an I-picture of the simple and main profiles. Outside of the picture,
// there is a constant value. It tells if the prediction is from the left.
//
// Parameters:
//   - n: the index of the block in the macroblock.
//   - near: tells which adjacent blocks are in the picture.
func (d *decoder) predictFirstMean(n int, near neighbors) (mean int, isLeft bool) {
	const middle = 1024
	at, stride := d.blockAt[n], d.blockStrides[n]
	left, corner, above := int(d.means[at-1]), int(d.means[at-1-stride]), int(d.means[at-stride])
	outside := 0
	if d.quantizer < firstOverlapQuantizer || !d.hasOverlap {
		scale := int(meanScales[d.quantizer])
		outside = (middle + scale/2) / scale
	}
	if !near.above {
		corner, above = outside, outside
	}
	if !near.left {
		corner, left = outside, outside
	}
	if absolute(above-corner) <= absolute(corner-left) {
		return left, true
	}
	return above, false
}

// predictMean predicts the mean value of a block. It tells if the prediction is from the left.
//
// Parameters:
//   - n: the index of the block in the macroblock.
//   - near: tells which adjacent blocks have intra prediction.
func (d *decoder) predictMean(n int, near neighbors) (mean int, isLeft bool) {
	present := absolute(int(d.quantizers[d.position]))
	inverse := int32(meanScales[present]) - 1
	if inverse < 0 {
		return 0, false
	}
	at, stride := d.blockAt[n], d.blockStrides[n]

	// scaled returns the mean value of a block as if it had the present quantizer.
	scaled := func(block, position int) int {
		mean, other := int32(d.means[block]), absolute(int(d.quantizers[position]))
		if other != 0 && other != present {
			mean = (mean*int32(meanScales[other])*inverses[inverse] + 0x20000) >> 18
		}
		return int(mean)
	}
	// The blocks 1 and 3 have the left block in the same macroblock, and the blocks 2 and 3 have the block above in it.
	columns, rows := 1, d.mbStride
	if n == 1 || n == 3 {
		columns = 0
	}
	if n == 2 || n == 3 {
		rows = 0
	}
	switch {
	case near.above && near.left:
		left, above := scaled(at-1, d.position-columns), scaled(at-stride, d.position-rows)
		corner := scaled(at-1-stride, d.position-columns-rows)
		if absolute(above-corner) <= absolute(corner-left) {
			return left, true
		}
		return above, false
	case near.above:
		return scaled(at-stride, d.position-rows), false
	case near.left:
		return scaled(at-1, d.position-columns), true
	}
	return 0, true
}

// intraKind tells to which type of picture an intra block belongs.
type intraKind uint8

// These are the values of [intraKind].
const (
	intraOld   intraKind = iota // An I-picture of the simple or main profile.
	intraOnly                   // An I-picture of the advanced profile.
	intraMixed                  // A picture that also has macroblocks with motion.
)

// readIntra reads the coefficients of an intra block. It returns false if the data is damaged.
//
// Parameters:
//   - b: gets the coefficients for the transform.
//   - n: the index of the block in the macroblock.
//   - isCoded: true if the block has more coefficients than the first one.
//   - quantizer: the quantizer. It is negative for a quantizer without a half step.
//   - near: tells which adjacent blocks can predict the block.
func (d *decoder) readIntra(b *blocks.Block, n int, isCoded bool, quantizer int, near neighbors) bool {
	*b = blocks.Block{}
	step := min(absolute(quantizer), 31)
	mean, isLeft := d.readMean(n, step), false
	predicted := 0
	if d.intraKind == intraOld {
		predicted, isLeft = d.predictFirstMean(n, near)
	} else {
		predicted, isLeft = d.predictMean(n, near)
	}
	mean += predicted
	at := d.blockAt[n]
	d.means[at] = int16(mean)
	b[0] = int16(mean * int(meanScales[step]))

	hasPrediction := d.predictsEdges && (near.above || near.left || d.intraKind == intraOld)
	values := &d.edges[at]
	scan := d.scan
	shift, part, source := scan.columnShift, 8, at-d.blockStrides[n]
	if isLeft {
		shift, part, source = scan.rowShift, 0, at-1
	}
	q := d.quantizerOf(quantizer)
	if !isCoded {
		*values = edgeValues{}
		if hasPrediction {
			copy(values[part:part+8], d.edges[source][part:part+8])
			if !d.scaleEdge(values[part:part+8], n, isLeft, near) {
				return false
			}
			for k := 1; k < 8; k++ {
				if v := values[part+k]; v != 0 {
					b[k<<shift] = q.apply(int(v))
				}
			}
		}
		return true
	}
	table := d.intraTable
	if n >= 4 {
		table = d.interTable
	}
	order := d.intraOrder(hasPrediction, isLeft)
	at = 1
	for isLast := false; !isLast; at++ {
		c, ok := d.r.read(table)
		if !ok {
			return false
		}
		if at += c.run; at >= len(b) {
			break
		}
		b[order[at]&63] = int16(c.value)
		isLast = c.isLast
	}
	if hasPrediction {
		edge := d.edges[source]
		if !d.scaleEdge(edge[part:part+8], n, isLeft, near) {
			return false
		}
		for k := 1; k < 8; k++ {
			b[k<<shift] += edge[part+k]
		}
	}
	for k := 1; k < 8; k++ {
		values[k], values[k+8] = b[k<<scan.rowShift], b[k<<scan.columnShift]
	}
	for k := 1; k < len(b); k++ {
		if v := b[k]; v != 0 {
			b[k] = q.apply(int(v))
		}
	}
	return true
}

// intraOrder returns the sequence of the coefficients of an intra block.
//
// Parameters:
//   - hasPrediction: true if the block has a prediction for the first row or column.
//   - isLeft: true if the prediction is from the left.
func (d *decoder) intraOrder(hasPrediction, isLeft bool) *[64]uint8 {
	directional := &d.scan.wide
	if isLeft {
		directional = &d.scan.tall
	}
	if d.intraKind == intraMixed {
		switch {
		case d.coding == progressive:
			return &d.scan.inter
		case hasPrediction && d.coding == interlacedFrame:
			return directional
		}
		return &interlacedOrder
	}
	switch {
	case d.predictsEdges && (hasPrediction || d.coding != interlacedFrame):
		return directional
	case d.coding == interlacedFrame:
		return &interlacedOrder
	}
	return &d.scan.intra
}

// scaleEdge changes the coefficients of an adjacent block, as if it had the same quantizer. It returns false if the data is
// damaged.
//
// Parameters:
//   - edge: the coefficients.
//   - n: the index of the present block in the macroblock.
//   - isLeft: true if the adjacent block is to the left, and false if it is above.
//   - near: tells which adjacent blocks can predict the block.
func (d *decoder) scaleEdge(edge []int16, n int, isLeft bool, near neighbors) bool {
	present := int(d.quantizers[d.position])
	if d.intraKind == intraOld {
		return true
	}
	if d.scaleOf(present) < 1 {
		return false
	}
	other := 0
	switch {
	case n == 3, isLeft && n == 1, !isLeft && n == 2:
		return true
	case isLeft && near.left && d.position > 0:
		other = int(d.quantizers[d.position-1])
	case !isLeft && near.above && d.position >= d.mbStride:
		other = int(d.quantizers[d.position-d.mbStride])
	}
	if other == 0 || d.scaleOf(other) == d.scaleOf(present) || d.scaleOf(other) == 0 {
		return true
	}
	factor := int32(d.scaleOf(other)) * inverses[d.scaleOf(present)-1]
	for k, v := range edge {
		edge[k] = int16((int32(v)*factor + 0x20000) >> 18)
	}
	return true
}

// scaleOf returns the number that is in proportion to a quantizer.
//
// Parameters:
//   - quantizer: the quantizer. It is negative for a quantizer without a half step.
func (d *decoder) scaleOf(quantizer int) int {
	if quantizer >= 0 && d.hasHalfStep {
		return quantizer * 2
	}
	return absolute(quantizer)*2 - 1
}
