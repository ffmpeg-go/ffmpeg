// Decoder for the J-pictures of Windows Media Video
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

// Ported to Go from libavcodec/intrax8.c in FFmpeg 9.1.

// Package intrax8 decodes the second type of intra pictures of Windows Media Video 8 and 9, the J-pictures. Each block has a
// prediction from the adjacent pixels in one of twelve directions.
package intrax8

import (
	"sync"

	"github.com/avsuite-go/ffmpeg/avcodec/blocks"
	"github.com/avsuite-go/ffmpeg/avcodec/mpegtables"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// These are the tables for the coefficients of a block. A picture selects the codes for each one.
const (
	levelsDirected = iota // The luma with one of the last directions.
	levelsChroma
	levelsLong // The luma if the adjacent blocks have many coefficients.
	levelsRest
)

const (
	noStep     = 64 // The number of coefficients to a table that the block does not use.
	firstBits  = 9  // The number of bits in the first step of a search.
	smallQuant = 13 // The smaller quantizers have their own tables.
)

// These are the codes. The indexes are those of the tables with the lengths.
var (
	directionCodes = sync.OnceValue(func() (tables [6]*bitio.VLC) {
		for i := range tables {
			tables[i] = makeCodes(7, directionLengths[i][:])
		}
		return tables
	})
	meanCodes = sync.OnceValue(func() (tables [2][8]*bitio.VLC) {
		for i := range tables {
			for j := range tables[i] {
				tables[i][j] = makeCodes(firstBits, meanLengths[i][j][:])
			}
		}
		return tables
	})
	levelCodes = sync.OnceValue(func() (tables [2][2][8]*bitio.VLC) {
		for i := range tables {
			for j := range tables[i] {
				for k := range tables[i][j] {
					tables[i][j][k] = makeCodes(firstBits, levelLengths[i][j][k][:])
				}
			}
		}
		return tables
	})
)

// orders has the orders of the coefficients.
var orders = [3]*[64]uint8{&mpegtables.WMVInterOrder, &mpegtables.WMVHorizontalOrder, &mpegtables.WMVVerticalOrder}

// orderOf has the index of the order for each direction.
var orderOf = [12]uint8{0, 2, 0, 1, 1, 1, 0, 2, 2, 0, 1, 2}

// weights has the scale of a coefficient for each position in the order. The unit is 1/256.
var weights = [64]int{
	256, 256, 256, 256, 256, 256, 259, 262, 265, 269, 272, 275, 278, 282, 285, 288, 292, 295, 299, 303, 306, 310, 314, 317,
	321, 325, 329, 333, 337, 341, 345, 349, 353, 358, 362, 366, 371, 375, 379, 384, 389, 393, 398, 403, 408, 413, 417, 422,
	428, 433, 438, 443, 448, 454, 459, 465, 470, 476, 482, 488, 493, 499, 505, 511,
}

// neighbor has the properties of a block that the subsequent blocks use.
type neighbor struct {
	count int // The number of coefficients.
	// side is 1 if the prediction was from above, and 2 if it was from the left. For the other directions, it is zero.
	side int
}

// Decoder decodes the pictures. The user can use it for all pictures with the same size.
type Decoder struct {
	mbWidth, mbHeight int
	neighbors         [2][]neighbor // The blocks of the even rows and of the odd rows.
	block             blocks.Block

	// These are the properties of the picture.
	r             *bitio.Reader
	planes        *[3]blocks.Plane
	quantizer     int
	multiplier    int
	offset        int
	filters       bool
	hasWeights    bool
	chromaMean    int // The scale of the mean value of a chroma block.
	tables        *[2][8]*bitio.VLC
	levels        [4]*bitio.VLC // The tables that the picture has selected, or nil.
	means         [3]*bitio.VLC
	directions    *bitio.VLC
	isSmall       int // It is 1 for a small quantizer.
	x, y          int // The position of the block in the luma.
	border        border
	edges         int // The adjacent blocks that are not in the picture.
	direction     int
	coded         int // The code for the direction, or zero.
	expectedCount int // The number of coefficients in the adjacent blocks.
	flat          int // The value of all pixels in the prediction, or -1.
}

// New returns a decoder.
//
// Parameters:
//   - mbWidth, mbHeight: the size of the pictures in macroblocks.
func New(mbWidth, mbHeight int) *Decoder {
	d := &Decoder{mbWidth: mbWidth, mbHeight: mbHeight}
	d.neighbors = [2][]neighbor{make([]neighbor, 2*mbWidth), make([]neighbor, 2*mbWidth)}
	return d
}

// Picture has the properties of a picture from its header.
type Picture struct {
	Planes     *[3]blocks.Plane
	Multiplier int // The quantizer, multiplied by two. It can be an odd number in Windows Media Video 9.
	Offset     int // The decoder adds this number to the absolute value of a coefficient.
	Filters    bool
}

// Decode decodes a picture. It returns the number of the last macroblock that is complete, for the concealment of errors. This is
// negative if the first row is damaged.
//
// Parameters:
//   - r: the bitstream after the header.
//   - p: the picture.
func (d *Decoder) Decode(r *bitio.Reader, p *Picture) (last int) {
	d.r, d.planes, d.multiplier, d.offset, d.filters = r, p.Planes, p.Multiplier, p.Offset, p.Filters
	d.quantizer = p.Multiplier >> 1
	d.levels, d.means, d.directions, d.isSmall = [4]*bitio.VLC{}, [3]*bitio.VLC{}, nil, 0
	if d.quantizer < smallQuant {
		d.isSmall = 1
	}
	if d.chromaMean = d.quantizer; d.quantizer >= 5 {
		d.chromaMean += (d.quantizer + 3) >> 3
	}
	d.hasWeights = r.Flag()
	d.x, d.y = 0, 0
	for d.y < 2*d.mbHeight && r.Left() >= 1 && d.decodeRow() {
		d.y++
	}
	return (d.y>>1-1)*d.mbWidth + d.x>>1 - 1
}

// decodeRow decodes a row of luma blocks, and the chroma after each second row. The result is false if it is damaged.
func (d *Decoder) decodeRow() bool {
	for d.x = 0; d.x < 2*d.mbWidth; d.x++ {
		if !d.decodeLuma() || d.x&d.y&1 != 0 && !d.decodeChroma() {
			return false
		}
	}
	return true
}

// decodeLuma decodes the current block of the luma. The result is false if it is damaged.
func (d *Decoder) decodeLuma() bool {
	d.setEdges(d.x, d.y)
	d.predictProperties()
	at := 8 * (d.y*d.planes[0].Stride + d.x)
	change := d.readBorder(0, at, d.quantizer)
	if change >= 2*d.quantizer {
		if !d.readDirection() {
			return false
		}
	} else {
		// The pixels are almost equal, thus there is no code for the direction.
		d.coded = 0
		switch {
		case d.edges&(noLeft|noAbove) != 0:
			d.direction = 0
		case d.direction == 1:
			d.direction = 11
		case d.direction == 2:
			d.direction = 10
		}
	}
	return d.decodeBlock(0, at)
}

// decodeChroma decodes the chroma blocks of the current macroblock. The result is false if they are damaged.
func (d *Decoder) decodeChroma() bool {
	d.setEdges(d.x>>1, d.y>>1)
	d.coded = 0
	var direction int
	switch {
	case d.edges&(noLeft|noAbove) == noLeft:
		direction = 4
	case d.edges&noAbove != 0:
		direction = 8
	default:
		direction = 4 * d.neighbors[0][d.x-1].side
	}
	for plane := 1; plane < 3; plane++ {
		at := 4 * ((d.y-1)*d.planes[plane].Stride + d.x - 1)
		d.direction = direction
		d.readBorder(plane, at, d.chromaMean)
		if !d.decodeBlock(plane, at) {
			return false
		}
	}
	return true
}

// setEdges finds the adjacent blocks that are not in the picture.
//
// Parameters:
//   - column, row: they are zero for the first blocks.
func (d *Decoder) setEdges(column, row int) {
	d.edges = 0
	if column == 0 {
		d.edges |= noLeft
	}
	if row == 0 {
		d.edges |= noAbove
	}
	if d.x >= 2*d.mbWidth-1 {
		d.edges |= noRight
	}
}

// predictProperties sets the direction and the number of coefficients from the adjacent blocks of the luma.
func (d *Decoder) predictProperties() {
	const mostCount = 16
	row, other := d.neighbors[d.y&1], d.neighbors[^d.y&1]
	switch d.edges & (noLeft | noAbove) {
	case noLeft:
		d.expectedCount, d.direction = other[0].count, 1
		return
	case noAbove:
		d.expectedCount, d.direction = d.neighbors[0][d.x-1].count, 2
		return
	case noLeft | noAbove:
		d.expectedCount, d.direction = mostCount, 0
		return
	}
	above, before, diagonal := other[d.x], row[d.x-1], other[d.x-1]
	d.expectedCount = min(above.count, before.count)
	if d.x&d.y != 0 { // This is not a condition for the edges, but it is part of the format.
		d.expectedCount = min(d.expectedCount, diagonal.count)
	}
	switch {
	case before.side == 2 || before.side == 1 && above.side == 2 && (d.isSmall == 0 || diagonal.side == 1):
		d.direction = 2
	case above.side == 1 || before.side == 1 && above.side == 2 && diagonal.side == 2:
		d.direction = 1
	default:
		d.direction = 0
	}
}

// readBorder reads the pixels around a block, and finds if the prediction is flat. It returns the difference between the pixels.
//
// Parameters:
//   - plane, at: the position of the block.
//   - scale: the scale of its mean value.
func (d *Decoder) readBorder(plane, at, scale int) int {
	const flat = 3 // The prediction does not use a direction if the difference is smaller.
	change, sum := d.border.read(&d.planes[plane], at, d.edges)
	if d.flat = -1; change < flat {
		d.flat = (sum + 9) * 6899 >> 17 // This is a division by the number of pixels, which is 19.
	}
	if change < scale || change < flat {
		d.direction = 0
	}
	return change
}

// directions has the directions for each code. The first index is the prediction for the direction.
var directions = [3][12]uint8{
	{0, 8, 4, 10, 11, 2, 6, 9, 1, 3, 5, 7},
	{4, 0, 8, 11, 10, 3, 5, 2, 6, 9, 1, 7},
	{8, 0, 4, 10, 11, 1, 7, 2, 6, 9, 3, 5},
}

// readDirection reads the direction of a luma block. The result is false if the code is damaged.
func (d *Decoder) readDirection() bool {
	if d.directions == nil {
		d.directions = directionCodes()[2*d.isSmall+int(d.r.Bits(1+d.isSmall))]
	}
	if d.coded = int(d.r.VLC(d.directions)); d.coded < 0 {
		return false
	}
	d.direction = int(directions[d.direction][d.coded])
	return true
}

// decodeBlock decodes the coefficients of a block and makes its pixels. The result is false if the block is damaged.
//
// Parameters:
//   - plane, at: the position of the block.
func (d *Decoder) decodeBlock(plane, at int) bool {
	scale := d.quantizer
	if plane > 0 {
		scale = d.chromaMean
	}
	mean, hasLevels, ok := d.readMean(plane)
	if !ok {
		return false
	}
	pix, stride := d.planes[plane].Pix, d.planes[plane].Stride
	count, isEmpty := 0, !hasLevels && mean == 0
	d.block = blocks.Block{}
	if hasLevels {
		if count, ok = d.readLevels(plane > 0); !ok {
			return false
		}
	}
	if d.flat >= 0 && !hasLevels && mean >= -1 && mean <= 1 {
		inverse := (1<<16 + scale>>1) / scale
		mean += (d.flat*inverse + 1<<12) >> 13
		writeFlat(pix[at:], stride, byte(min(max((mean*scale+4)>>3, 0), 255)))
		isEmpty = false
	} else {
		d.block[0] = int16(mean * scale)
		if (mean < -1 || mean > 1) && d.edges&(noLeft|noAbove) != noLeft|noAbove {
			removeSlope(&d.block, d.direction, int(d.block[0]))
		}
		if d.flat >= 0 {
			writeFlat(pix[at:], stride, byte(d.flat))
		} else {
			predictions[d.direction](&d.border, pix[at:], stride)
		}
		if !isEmpty {
			blocks.InverseWMV.Best(&d.block)
			blocks.Add.Best(pix[at:], stride, &d.block)
		}
	}
	if plane == 0 {
		d.neighbors[d.y&1][d.x] = neighbor{count, sideOf[d.direction]}
	}
	if d.filters {
		d.filter(pix, at, stride, isEmpty)
	}
	return true
}

// sideOf has the property side of a [neighbor] for each direction.
var sideOf = [12]int{4: 1, 8: 2}

// filter filters the edges of a block. An edge does not change if the block continues the pixels on the other side.
//
// Parameters:
//   - pix, at, stride: the pixels.
//   - isEmpty: the block is equal to its prediction.
func (d *Decoder) filter(pix []byte, at, stride int, isEmpty bool) {
	if d.edges&noAbove == 0 && !(isEmpty && d.direction&^4 == 0) {
		filterEdge(pix, at, stride, 1, d.quantizer)
	}
	if d.edges&noLeft == 0 && !(isEmpty && d.direction&^8 == 0) {
		filterEdge(pix, at, 1, stride, d.quantizer)
	}
}

// writeFlat sets all pixels of a block.
//
// Parameters:
//   - dst, stride: the pixels.
//   - v: the value.
func writeFlat(dst []byte, stride int, v byte) {
	for y := range 8 {
		fill(dst[y*stride:][:8], v)
	}
}

// meanStarts has the first value for each code of a mean value. The additional bits select the value and its sign.
var meanStarts = [17]uint8{0, 1, 2, 3, 4, 5, 7, 9, 13, 17, 25, 33, 49, 65, 97, 129, 193}

// readMean reads the mean value of a block. It tells if there are more coefficients, and if the code is correct.
//
// Parameters:
//   - plane: the number of the plane.
func (d *Decoder) readMean(plane int) (level int, hasLevels, ok bool) {
	const onlyMean = 17 // The first code for a block without other coefficients.
	mode := 0
	if plane > 0 {
		mode = 2
	} else if d.expectedCount > 0 {
		mode = 1
	}
	if d.means[mode] == nil {
		d.means[mode] = meanCodes()[d.isSmall][d.r.Bits(3)]
	}
	code := int(d.r.VLC(d.means[mode]))
	if code < 0 {
		return 0, false, false
	}
	if hasLevels = code < onlyMean; !hasLevels {
		code -= onlyMean
	}
	if code == 0 {
		return 0, hasLevels, true
	}
	size := (code + 1) >> 1
	if size > 1 {
		size--
	}
	extra := int(d.r.Bits(size))
	level = int(meanStarts[code]) + extra>>1
	if extra&1 != 0 {
		level = -level
	}
	return level, hasLevels, true
}

// readLevels reads the coefficients after the mean value. It returns their number, and false if the block is damaged.
//
// Parameters:
//   - isChroma: the block is in a chroma plane.
func (d *Decoder) readLevels(isChroma bool) (count int, ok bool) {
	mode, switchAt, hasWeights := levelsChroma, noStep, d.hasWeights
	if !isChroma {
		hasWeights = hasWeights && d.coded > 2
		switch {
		case d.coded > 4:
			mode = levelsDirected
		case d.expectedCount > 1:
			mode, switchAt = levelsLong, d.expectedCount
		default:
			mode = levelsRest
		}
	}
	d.selectLevels(mode)
	order := orders[orderOf[d.direction]]
	for at, isLast := 0, false; !isLast; {
		if count++; count >= switchAt {
			mode = levelsRest
			d.selectLevels(mode)
		}
		var run, level int
		if run, level, isLast = d.readLevel(d.levels[mode]); run < 0 {
			return 0, false
		}
		if at += run + 1; at > 63 {
			return 0, false
		}
		if level = (level+1)*d.multiplier + d.offset; d.r.Flag() {
			level = -level
		}
		if hasWeights {
			level = level * weights[at] >> 8
		}
		d.block[order[at]] = int16(level)
	}
	return count, true
}

// selectLevels reads the number of a table for the coefficients at its first use in the picture.
//
// Parameters:
//   - mode: the coefficients that use the table.
func (d *Decoder) selectLevels(mode int) {
	if d.levels[mode] == nil {
		d.levels[mode] = levelCodes()[d.isSmall][mode>>1][d.r.Bits(3)]
	}
}

// levelCode is the meaning of a code for a coefficient. The code can have more bits after it. These make the number of zeros or the
// level larger.
type levelCode struct {
	run, level int // The level is the absolute value minus one.
	bits       int // The number of the additional bits.
	addsLevel  bool
	isLast     bool
}

// These codes do not have a [levelCode].
const (
	mixedCode     = 73 // Five bits select the numbers from mixedLevels.
	mixedLastCode = 74
	shortLevel    = 75 // The numbers follow, and the level has four bits.
	longLevel     = 76 // The same with seven bits.
)

// shortLevels has the first codes. There are no bits after them.
var shortLevels = func() (codes [46]levelCode) {
	const half = len(codes) / 2
	for i := range half {
		c := levelCode{run: i}
		switch {
		case i == 22:
			c = levelCode{level: 3}
		case i >= 20:
			c = levelCode{run: i - 20, level: 2}
		case i >= 16:
			c = levelCode{run: i - 16, level: 1}
		}
		codes[i] = c
		c.isLast = true
		codes[half+i] = c
	}
	return codes
}()

// longLevels has the codes after those in shortLevels.
var longLevels = [27]levelCode{
	{16, 0, 3, false, false}, {24, 0, 3, false, false}, {4, 1, 2, false, false}, {8, 1, 3, false, false},
	{32, 0, 5, false, false}, {16, 1, 4, false, false}, {0, 4, 2, true, false}, {0, 8, 2, true, false},
	{0, 12, 2, true, false}, {0, 16, 3, true, false}, {0, 24, 3, true, false}, {1, 3, 2, true, false},
	{1, 7, 3, true, false}, {16, 0, 2, false, true}, {20, 0, 2, false, true}, {24, 0, 2, false, true},
	{28, 0, 2, false, true}, {32, 0, 4, false, true}, {48, 0, 4, false, true}, {4, 1, 2, false, true},
	{8, 1, 3, false, true}, {16, 1, 4, false, true}, {0, 4, 2, true, true}, {0, 8, 3, true, true},
	{0, 16, 4, true, true}, {1, 3, 2, true, true}, {1, 7, 3, true, true},
}

// mixedLevels has the numbers of zeros and the levels for mixedCode. Each byte has a number of zeros in the upper four bits.
var mixedLevels = [32]uint8{
	0x22, 0x32, 0x33, 0x53, 0x23, 0x42, 0x43, 0x63, 0x24, 0x52, 0x34, 0x73, 0x25, 0x62, 0x44, 0x83,
	0x26, 0x72, 0x35, 0x54, 0x27, 0x82, 0x45, 0x64, 0x28, 0x92, 0x36, 0x74, 0x29, 0xa2, 0x46, 0x84,
}

// readLevel reads the number of zeros and the level of a coefficient. The level is the absolute value minus one. The number of
// zeros is negative if the code is damaged.
//
// Parameters:
//   - table: the codes.
func (d *Decoder) readLevel(table *bitio.VLC) (run, level int, isLast bool) {
	r := d.r
	code := int(r.VLC(table))
	switch {
	case code < len(shortLevels):
		if code < 0 {
			return -1, 0, true
		}
		c := &shortLevels[code]
		return c.run, c.level, c.isLast
	case code < mixedCode:
		c := &longLevels[code-len(shortLevels)]
		extra := int(r.Bits(c.bits))
		if c.addsLevel {
			return c.run, c.level + extra, c.isLast
		}
		return c.run + extra, c.level, c.isLast
	case code <= mixedLastCode:
		mixed := int(mixedLevels[r.Bits(5)])
		return mixed >> 4, mixed & 15, code == mixedLastCode
	}
	size := 4
	if code == longLevel {
		size = 7
	}
	level = int(r.Bits(size))
	run = int(r.Bits(6))
	return run, level, r.Flag()
}

// removeSlope removes the mean value from the other coefficients. The prediction already has a part of the change between the
// adjacent pixels and the block.
//
// Parameters:
//   - b: the coefficients.
//   - direction: the direction of the prediction.
//   - mean: the mean value.
func removeSlope(b *blocks.Block, direction, mean int) {
	part := func(factor int) int16 { return int16((factor*mean + 0x8000) >> 16) }
	switch direction {
	case 0, 5, 6, 7:
		for i, factor := range [8]int{1: 3811, 487, 506, 135, 173, 61, 42} {
			b[i] -= part(factor)
			b[8*i] -= part(factor)
		}
		for i, factor := range [6]int{1: 1084, 135, 135, 42, 61} {
			b[8+i] += part(factor)
			if i > 1 {
				b[8*i+1] += part(factor)
			}
		}
		b[4*8+4] += part(42)
	case 3, 4, 11:
		for i, factor := range slopes {
			b[8*(2*i+1)] -= part(factor)
		}
	case 8, 9, 10:
		for i, factor := range slopes {
			b[2*i+1] -= part(factor)
		}
	}
}

// slopes has the factors for the odd coefficients if the prediction has only one side.
var slopes = [4]int{6269, 708, 172, 73}
