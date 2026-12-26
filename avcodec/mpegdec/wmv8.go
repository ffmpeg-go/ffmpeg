// Windows Media Video 8 decoder
// Copyright (c) 2002 The FFmpeg Project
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

// Ported to Go from libavcodec/wmv2dec.c in FFmpeg 9.1.

package mpegdec

import (
	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/blocks"
	"github.com/avsuite-go/ffmpeg/avcodec/intrax8"
	"github.com/avsuite-go/ffmpeg/avcodec/mpegtables"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// transform is the size of the transforms in a block.
type transform int

const (
	transformFull transform = iota
	transformWide           // Two transforms with 8 columns and 4 rows.
	transformTall           // Two transforms with 4 columns and 8 rows.
)

// skipMethod tells how a P-picture stores which macroblocks have no data.
type skipMethod int

const (
	skipNone    skipMethod = iota // All macroblocks have data.
	skipBits                      // There is a bit for each macroblock.
	skipRows                      // A row can have one bit for all macroblocks.
	skipColumns                   // The same for a column.
)

// wmv8 is the decoder for Windows Media Video 8.
type wmv8 struct {
	microsoft
	directed *intrax8.Decoder

	// These are the properties of the stream.
	hasLongFilter bool // Each P-picture tells if it uses the longer filter for the motion compensation.
	hasTransforms bool // The blocks can have different transforms.
	hasDirected   bool // Each I-picture tells if it is a J-picture.
	selectsVector bool // A macroblock can select the prediction of its vector.
	canSelect     bool // The macroblocks can select tables.

	// These are the properties of the picture.
	patternTable     int
	usesLongFilter   bool
	changesTransform bool // The macroblocks select the transform.

	// These are the properties of the macroblock.
	blocksSelect bool // Each block selects the transform.
	transform    transform
	transforms   [6]transform
	second       [6]blocks.Block // The coefficients of the second transform of each block.
	quarter      int             // The number of quarters of a pixel that the vector does not have.
}

// openWMV8 returns a decoder for Windows Media Video 8.
//
// Parameters: refer to [avcodec.DecoderDescriptor].
func openWMV8(stream *avcodec.Parameters, _ *avutil.Options) (avcodec.Decoder, error) {
	d := new(wmv8)
	if err := d.initializeMicrosoft(stream, d, versionWMV8); err != nil {
		return nil, err
	}
	d.inverse, d.hasMean = blocks.InverseWMV.Best, false
	d.directed = intrax8.New(d.mbWidth, d.mbHeight)
	d.readExtradata(stream.Extradata)
	return d, nil
}

// readExtradata reads the header of the stream. The decoder also accepts a stream without a header.
//
// Parameters:
//   - data: the header.
func (d *wmv8) readExtradata(data []byte) {
	const size = 4
	if len(data) < size {
		return
	}
	r := bitio.NewReader(data[:size])
	r.Skip(5 + 11) // The frame rate and the bit rate.
	d.hasLongFilter = r.Flag()
	d.filters = r.Flag()
	d.hasTransforms = r.Flag()
	d.hasDirected = r.Flag()
	d.selectsVector = r.Flag()
	d.canSelect = r.Flag()
	if slices := int(r.Bits(3)); slices != 0 {
		d.rows = d.mbHeight / slices
	}
}

// readHeader implements [format].
func (d *wmv8) readHeader() error {
	r := &d.r
	if d.picture = avutil.PictureI; r.Flag() {
		d.picture = avutil.PictureP
	} else {
		r.Skip(7)
	}
	if d.quantizer = int(r.Bits(5)); d.quantizer == 0 {
		return errHeader
	}
	if d.picture == avutil.PictureP && d.isEmpty(*r) {
		return errNotCoded
	}
	return nil
}

// isEmpty tells if no macroblock of the P-picture has data.
//
// Parameters:
//   - r: the bitstream after the first part of the header.
func (d *wmv8) isEmpty(r bitio.Reader) bool {
	count := d.mbHeight
	switch skipMethod(r.Bits(2)) {
	case skipNone, skipBits:
		return false
	case skipColumns:
		count = d.mbWidth
	}
	for range count {
		if !r.Flag() {
			return false
		}
	}
	return true
}

// begin implements [format]. It reads the second part of the header.
func (d *wmv8) begin() (isComplete bool, err error) {
	r := &d.r
	d.levelBits, d.runBits, d.selects = 0, 0, false
	if d.picture == avutil.PictureI {
		d.roundsDown = true
		if d.hasDirected && r.Flag() {
			d.decodeDirected()
			return true, nil
		}
		if d.selects = d.canSelect && r.Flag(); !d.selects {
			d.readRunTables(true)
		}
		if d.meanTable = int(r.Bit()); d.isTooSmall() {
			return false, errHeader
		}
		return false, nil
	}
	if !d.readSkipped() {
		return false, errHeader
	}
	d.patternTable = patternTables[min((d.quantizer-1)/10, 2)][readTernary(r)]
	d.usesLongFilter = d.hasLongFilter && r.Flag()
	if d.hasTransforms {
		if d.changesTransform = !r.Flag(); !d.changesTransform {
			d.transform = transform(readTernary(r))
		}
	}
	if d.selects = d.canSelect && r.Flag(); !d.selects {
		d.readRunTables(false)
	}
	if r.Left() < 2 {
		return false, errHeader
	}
	d.meanTable, d.vectorTable = int(r.Bit()), int(r.Bit())
	d.roundsDown = !d.roundsDown
	return false, nil
}

// patternTables has the number of the table for the patterns. The first index depends on the quantizer.
var patternTables = [3][3]int{{0, 2, 1}, {1, 0, 2}, {2, 1, 0}}

// decodeDirected decodes a J-picture.
func (d *wmv8) decodeDirected() {
	last := d.directed.Decode(&d.r, &intrax8.Picture{
		Planes: &d.current.planes, Multiplier: 2 * d.quantizer, Offset: (d.quantizer - 1) | 1, Filters: d.filters,
	})
	for i := range d.current.quantizers {
		d.current.quantizers[i] = uint8(d.quantizer)
	}
	d.status.AddSlice(0, last, false)
}

// readSkipped reads which macroblocks have no data. The result is false if the data are too short.
func (d *wmv8) readSkipped() bool {
	r := &d.r
	method := skipMethod(r.Bits(2))
	lines, count, step, next := d.mbHeight, d.mbWidth, 1, d.mbWidth
	if method == skipColumns {
		lines, count, step, next = count, lines, next, step
	}
	if method == skipBits && r.Left() < lines*count {
		return false
	}
	coded := 0
	for i := range lines {
		isAll := false
		if method == skipRows || method == skipColumns {
			if r.Left() < 1 {
				return false
			}
			if isAll = r.Flag(); !isAll && r.Left() < count {
				return false
			}
		}
		for j := range count {
			k := kindForward
			if isAll || method != skipNone && r.Flag() {
				k |= kindSkip
			} else {
				coded++
			}
			d.current.kinds[i*next+j*step] = k
		}
	}
	return coded <= r.Left()
}

// readMacroblock implements [format].
func (d *wmv8) readMacroblock() result {
	if d.current.kinds[d.mb].has(kindSkip) {
		d.quarter = 0
		d.skip(false)
		return resultNext
	}
	r := &d.r
	if r.Left() <= 0 {
		return resultError
	}
	pattern := d.readType(changedPatterns()[d.patternTable])
	if d.intra {
		d.predictsAC = r.Flag()
		d.selectTables(pattern)
	} else {
		d.predictsAC = false
		v := d.readPrediction()
		if d.selectTables(pattern); pattern != 0 {
			if d.blocksSelect = d.hasTransforms && d.changesTransform && r.Flag(); d.hasTransforms && d.changesTransform && !d.blocksSelect {
				d.transform = transform(readTernary(r))
			}
		}
		v = d.readVector(v)
		if d.quarter = 0; d.usesLongFilter && (v.x|v.y)&1 != 0 {
			d.quarter = int(r.Bit())
		}
		d.vectors[0][0] = v
	}
	d.clearBlocks()
	for n := range d.blocks {
		isCoded, ok := pattern<<n&32 != 0, false
		if d.intra {
			ok = d.readBlock(&d.blocks[n], n, isCoded, nil)
		} else {
			ok = d.readInter(n, isCoded)
		}
		if !ok {
			return resultError
		}
	}
	return resultNext
}

// readPrediction returns the prediction for the vector of a macroblock. If the vectors to the left and above are very different,
// the bitstream can select one of them.
func (d *wmv8) readPrediction() point {
	const large = 8
	if d.x > 0 && !d.isFirstLine && !d.usesLongFilter && d.selectsVector {
		table, at := d.current.vectors[0], d.at[0]
		left, above := table[at-1].point(), table[at-d.blockStride].point()
		if max(left.x-above.x, above.x-left.x, left.y-above.y, above.y-left.y) >= large {
			if d.r.Flag() {
				return above
			}
			return left
		}
	}
	return d.predictVector(0, 0)
}

// readInter reads the coefficients of an inter block. The result is false if it is damaged.
//
// Parameters:
//   - n: the number of the block.
//   - isCoded: the block has coefficients.
func (d *wmv8) readInter(n int, isCoded bool) bool {
	if !isCoded {
		return d.readBlock(nil, n, false, nil)
	}
	if d.blocksSelect {
		d.transform = transform(readTernary(&d.r))
	}
	d.transforms[n] = d.transform
	order := &mpegtables.WideOrder
	switch d.transform {
	case transformFull:
		return d.readBlock(&d.blocks[n], n, true, d.interOrder)
	case transformTall:
		order = &mpegtables.TallOrder
	}
	const first, second = 1, 2
	parts := [3]int{second, first | second, first}[readTernary(&d.r)]
	if parts&first != 0 && !d.readBlock(&d.blocks[n], n, true, order) || parts&second != 0 && !d.readBlock(&d.second[n], n, true, order) {
		return false
	}
	d.last[n] = 63
	return true
}

// addBlock implements [format].
func (d *wmv8) addBlock(n int, dst []byte, stride int) {
	switch d.transforms[n] {
	case transformFull:
		d.decoder.addBlock(n, dst, stride)
		return
	case transformWide:
		blocks.AddWide(dst, stride, &d.blocks[n])
		blocks.AddWide(dst[4*stride:], stride, &d.second[n])
	case transformTall:
		blocks.AddTall(dst, stride, &d.blocks[n])
		blocks.AddTall(dst[4:], stride, &d.second[n])
	}
	d.second[n] = blocks.Block{}
}

// move implements [format].
func (d *wmv8) move(direction int, reference *shown, mode blocks.Mode) {
	if !d.usesLongFilter {
		d.decoder.move(direction, reference, mode)
		return
	}
	v := d.vectors[0][0]
	at := point{min(max(16*d.x+v.x>>1, -16), d.width), min(max(16*d.y+v.y>>1, -16), d.height)}
	x, isHalf := 2*(v.x&1)+d.quarter, v.y&1 != 0
	// There are no parts of pixels at the ends of the area.
	if at.x == -16 || at.x == d.width {
		x = 0
	}
	if at.y == -16 || at.y == d.height {
		isHalf = false
	}
	const size = 1 + 16 + 2 // The filters use one more pixel before the block, and two after it.
	src, stride := reference.planes[0].Block(at.x-1, at.y-1, size, size, d.spare, reference.planes[0].Stride)
	for n := range 4 {
		column, row := 8*(n&1), 8*(n>>1)
		blocks.PutWMV(d.pixels(0, column, row), d.current.planes[0].Stride, src, stride, (1+row)*stride+1+column, x, isHalf)
	}
	v = point{min(v.x&3, 1) + v.x>>2<<1, min(v.y&3, 1) + v.y>>2<<1}
	at, half := d.limit(point{8*d.x + v.x>>1, 8*d.y + v.y>>1}, point{v.x & 1, v.y & 1}, 8)
	d.moveBlock(reference, 1, mode, blocks.Size8, at, half.x+2*half.y, 8)
	d.moveBlock(reference, 2, mode, blocks.Size8, at, half.x+2*half.y, 8)
}
