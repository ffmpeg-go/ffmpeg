// Motion compensation of VC-1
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

// Ported to Go from libavcodec/vc1_mc.c in FFmpeg 9.1.

package vc1

import (
	"github.com/avsuite-go/ffmpeg/avcodec/blocks"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// reference is a picture for the prediction.
type reference struct {
	planes       *[3]blocks.Plane
	isInterlaced bool
	change       *compensation
}

// These are the indexes of the references.
const (
	previousReference = iota
	nextReference
	currentReference // The first field of the present picture.
	referenceCount
)

// setReferences prepares the references for the present picture.
func (d *decoder) setReferences() {
	d.references = [referenceCount]reference{currentReference: {&d.current.planes, true, d.brightness.current}}
	if p := d.previous; p != nil {
		d.references[previousReference] = reference{&p.planes, p.frame.Interlaced, d.last}
	}
	if p := d.next; p != nil {
		d.references[nextReference] = reference{&p.planes, p.frame.Interlaced, d.following}
	}
}

// referenceFor returns the reference for a direction. It returns nil if the picture is absent.
//
// Parameters:
//   - direction: 0 for the previous picture, and 1 for the next one.
//   - isOpposite: true if the vector points to the field with the other rows.
func (d *decoder) referenceFor(direction int, isOpposite bool) *reference {
	index := previousReference
	switch {
	case direction == 1:
		index = nextReference
	case isOpposite && d.isSecondField:
		index = currentReference
	}
	if r := &d.references[index]; r.planes != nil {
		return r
	}
	return nil
}

// isFieldOpposite tells if the vectors of a direction point to the field with the other rows.
//
// Parameters:
//   - direction: 0 for the previous picture, and 1 for the next one.
func (d *decoder) isFieldOpposite(direction int) bool {
	return d.coding == twoFields && d.isBottom != d.toBottom[direction]
}

// area is a block of a reference.
type area struct {
	plane *blocks.Plane
	table *[2][256]uint8 // The new values of the pixels for each field, or nil.
	x, y  int            // The position in the plane.
	step  int            // The distance between two rows. It is 2 for the rows of one field.
	isTwo bool           // The plane has two fields, thus the rows of each field continue after the edges of the picture.
}

// fetch returns the pixels of a block, and the distance between two rows. It copies the pixels only if this is necessary.
//
// Parameters:
//   - a: the block.
//   - size: the number of columns and rows.
func (d *decoder) fetch(a *area, size int) []byte {
	p, stride := a.plane, a.plane.Stride*a.step
	height := p.Height
	if a.isTwo {
		height &^= 1
	}
	isInside := a.x >= 0 && a.y >= 0 && a.x+size <= p.Width && a.y+(size-1)*a.step < height
	if isInside && a.table == nil && !d.isReducedRange {
		return p.Pix[a.y*p.Stride+a.x:]
	}
	if p.Width == 0 || height == 0 {
		return d.spare
	}
	for i := range size {
		y := a.y + i*a.step
		inside := min(max(y, 0), height-1)
		if a.isTwo {
			inside = 2*min(max(y>>1, 0), height/2-1) + y&1
		}
		row, out := p.Pix[inside*p.Stride:][:p.Width], d.spare[i*stride:][:size]
		if a.x >= 0 && a.x+size <= p.Width {
			copy(out, row[a.x:])
		} else {
			for j := range out {
				out[j] = row[min(max(a.x+j, 0), p.Width-1)]
			}
		}
		if d.isReducedRange {
			for j, v := range out {
				out[j] = byte((int(v)-128)>>1 + 128)
			}
		}
		if a.table != nil {
			table := &a.table[y&1]
			for j, v := range out {
				out[j] = table[v]
			}
		}
	}
	return d.spare
}

// limitPosition moves the position of a block that is too far outside of the picture.
//
// Parameters:
//   - p: the position.
//   - shift: 0 for luma, and 1 for chroma.
func (d *decoder) limitPosition(p point, shift uint) point {
	if d.profile != profileAdvanced {
		return p.limit(point{-16 >> shift, -16 >> shift}, point{d.mbWidth * 16 >> shift, d.mbHeight * 16 >> shift})
	}
	width, height := d.stream.Width>>shift, d.stream.Height>>shift
	least, most := point{-17, -18}, point{width, height}
	if shift > 0 {
		least = point{-8, -8}
	}
	switch {
	case d.coding == interlacedFrame:
		least.y += p.y & 1
		most.y += p.y & 1
	case shift == 0:
		most.y++
	}
	return p.limit(least, most)
}

// movement is the prediction of one or more blocks from a reference.
type movement struct {
	*reference
	isBottom bool // For fields, the rows of the reference are the bottom rows.
	average  bool // The result is the average with the pixels that are already there.
	perField bool // For frames, the vector is for one field.
}

// steps returns the distance between two rows, in rows of the picture.
//
// Parameters:
//   - isField: true if the picture has two fields.
func (m *movement) steps(isField bool) int {
	if isField || m.perField {
		return 2
	}
	return 1
}

// row returns the row in the picture for a row in the present field or frame.
//
// Parameters:
//   - y: the row.
//   - isField: true if the picture has two fields.
func (m *movement) row(y int, isField bool) int {
	switch {
	case !isField:
		return y
	case m.isBottom:
		return 2*y + 1
	}
	return 2 * y
}

// moveLuma predicts a square of luma.
//
// Parameters:
//   - m: the source.
//   - dst: gets the pixels.
//   - at: the position of the source.
//   - v: the vector. Only the quarters are important.
//   - size: blocks.Size16 or blocks.Size8.
func (d *decoder) moveLuma(m *movement, dst []byte, at, v point, size int) {
	isField := d.coding == twoFields
	a := area{plane: &m.planes[0], x: at.x, y: m.row(at.y, isField), step: m.steps(isField), isTwo: m.isInterlaced}
	if m.change.isActive {
		a.table = &m.change.luma
	}
	down, average, stride := 0, 0, a.plane.Stride*a.step
	if d.roundsDown {
		down = 1
	}
	if m.average {
		average = 1
	}
	x, y, width := v.x&3, v.y&3, 16>>size
	switch {
	case !d.hasLongFilter:
		d.moveHalf(dst, d.fetch(&a, width+1), stride, size, y&2|x>>1, down, m.average)
	case x|y == 0:
		d.moveHalf(dst, d.fetch(&a, width), stride, size, 0, 0, m.average)
	default:
		a.x, a.y = a.x-1, a.y-a.step
		longMoves[average][size].Best(dst, d.fetch(&a, width+3), stride, x, y, down)
	}
}

// moveChroma predicts squares of the two chroma planes.
//
// Parameters:
//   - m: the source.
//   - x, y: the first pixel of the square in the target.
//   - at, v: refer to moveLuma.
//   - size: the number of columns and rows, 8 or 4.
func (d *decoder) moveChroma(m *movement, x, y int, at, v point, size int) {
	isField := d.coding == twoFields
	round, average, small := 32, 0, 0
	if d.roundsDown {
		round = 28
	}
	if m.average {
		average = 1
	}
	if size == 4 {
		small = 1
	}
	for i := 1; i < 3; i++ {
		a := area{plane: &m.planes[i], x: at.x, y: m.row(at.y, isField), step: m.steps(isField), isTwo: m.isInterlaced}
		if m.change.isActive {
			a.table = &m.change.chroma
		}
		t := &d.targets[i]
		stride := a.plane.Stride * a.step
		blocks.EighthPels[average][small].Best(t.pix[y*t.stride+x:], d.fetch(&a, size+1), stride, v.x&3*2, v.y&3*2, round)
	}
}

// halveVector returns the vector of the chroma for a vector of the luma.
//
// Parameters:
//   - v: the vector.
func halveVector(v point) point {
	// halve rounds three quarters up.
	halve := func(value int) int {
		if value&3 == 3 {
			value++
		}
		return value >> 1
	}
	return point{halve(v.x), halve(v.y)}
}

// roundVector removes the quarters of a vector for the chroma.
//
// Parameters:
//   - v: the vector.
//   - change: -1 to round to the nearest smaller value, and 1 to round to the larger one.
func roundVector(v point, change int) point {
	// round changes one part.
	round := func(value int) int {
		if value < 0 {
			return value - change*(value&1)
		}
		return value + change*(value&1)
	}
	return point{round(v.x), round(v.y)}
}

// fieldBias returns the vertical distance between a field and the field with the other rows.
func (d *decoder) fieldBias() point {
	if d.isBottom {
		return point{0, 2}
	}
	return point{0, -2}
}

// lacksReference tells if a prediction is not possible, because there is no picture before the present one.
//
// Parameters:
//   - toBottom: true if the vectors point to the bottom field.
func (d *decoder) lacksReference(toBottom bool) bool {
	return d.previous == nil && (d.coding != twoFields || toBottom && d.isBottom)
}

// moveMacroblock predicts a macroblock with one vector.
//
// Parameters:
//   - direction: 0 for the previous picture, and 1 for the next one.
func (d *decoder) moveMacroblock(direction int) {
	if d.lacksReference(d.toBottom[direction]) {
		return
	}
	v := d.vectors[direction][0]
	if d.kind == avutil.PictureP {
		// The B-pictures use these.
		for _, at := range d.blockAt[:4] {
			d.current.vectors[1][at+d.halfLuma] = v.vector()
		}
	}
	chroma := halveVector(v)
	d.information[d.position].chroma = chroma.vector()
	isOpposite := d.isFieldOpposite(direction)
	if isOpposite {
		v, chroma = v.add(d.fieldBias()), chroma.add(d.fieldBias())
	}
	if d.hasFastChroma && d.coding != interlacedFrame {
		chroma = roundVector(chroma, -1)
	}
	source := d.referenceFor(direction, isOpposite)
	if source == nil {
		return
	}
	d.predictMacroblock(&movement{reference: source, isBottom: d.toBottom[direction]}, v, chroma)
	if d.coding == twoFields {
		d.opposite[direction][d.blockAt[4]+d.halfChroma] = isOpposite
		d.opposite[direction][d.blockAt[5]+d.halfChroma] = isOpposite
	}
}

// addNext changes the prediction of a macroblock into the average with the prediction from the next picture.
func (d *decoder) addNext() {
	source := d.referenceFor(1, false)
	if source == nil {
		return
	}
	v := d.vectors[1][0]
	chroma := halveVector(v)
	if d.isFieldOpposite(1) {
		v, chroma = v.add(d.fieldBias()), chroma.add(d.fieldBias())
	}
	if d.hasFastChroma {
		chroma = roundVector(chroma, 1)
	}
	d.predictMacroblock(&movement{reference: source, isBottom: d.toBottom[1], average: true}, v, chroma)
}

// predictMacroblock predicts all planes of a macroblock.
//
// Parameters:
//   - m: the source.
//   - v: the vector of the luma.
//   - chroma: the vector of the chroma.
func (d *decoder) predictMacroblock(m *movement, v, chroma point) {
	luma := &d.targets[0]
	at := d.limitPosition(point{16*d.x + v.x>>2, 16*d.y + v.y>>2}, 0)
	d.moveLuma(m, luma.pix[16*(d.y*luma.stride+d.x):], at, v, blocks.Size16)
	at = d.limitPosition(point{8*d.x + chroma.x>>2, 8*d.y + chroma.y>>2}, 1)
	d.moveChroma(m, 8*d.x, 8*d.y, at, chroma, 8)
}

// moveBlock predicts a luma block.
//
// Parameters:
//   - n: the index of the block.
//   - direction: 0 for the previous picture, and 1 for the next one.
//   - average: refer to [movement].
func (d *decoder) moveBlock(n, direction int, average bool) {
	if d.lacksReference(d.toBottom[direction]) {
		return
	}
	v := d.vectors[direction][n]
	isOpposite := d.isFieldOpposite(direction)
	source := d.referenceFor(direction, isOpposite)
	if source == nil {
		return
	}
	if isOpposite {
		v = v.add(d.fieldBias())
	}
	perField := d.coding == interlacedFrame && d.hasFieldVector[d.blockAt[n]]
	switch {
	case d.coding == twoFields && d.kind == avutil.PictureP && n == 3:
		both, opposite := d.combineFieldVectors(0)
		d.current.vectors[1][d.blockAt[0]+d.halfLuma] = both.vector()
		for _, at := range d.blockAt[:4] {
			d.opposite[1][at+d.halfLuma] = opposite > 2
		}
	case d.coding == interlacedFrame:
		if d.kind == avutil.PictureP {
			d.current.vectors[1][d.blockAt[n]] = v.vector()
		}
		at := point{16*d.x + v.x>>2, 8*d.y + v.y>>3}
		inside := at.limit(point{-17, -18}, point{d.stream.Width, d.stream.Height>>1 + 1})
		v.x += 4 * (inside.x - at.x)
		v.y += 8 * (inside.y - at.y)
	}
	luma := &d.targets[0]
	column, row, step := 16*d.x+n&1*8, 16*d.y+n>>1*8, 1
	if perField {
		row = 16*d.y + n>>1
		step = 2
	}
	at := d.limitPosition(point{column + v.x>>2, row + v.y>>2}, 0)
	m := movement{reference: source, isBottom: d.toBottom[direction], average: average && d.hasLongFilter, perField: step == 2}
	d.moveLuma(&m, luma.pix[row*luma.stride+column:], at, v, blocks.Size8)
}

// combine returns one vector for some of the four vectors of a macroblock.
//
// Parameters:
//   - v: the vectors.
//   - selected: true for each vector to use. At least two are necessary.
func combine(v *[4]point, selected [4]bool) point {
	list := make([]point, 0, 4)
	for i, isSelected := range selected {
		if isSelected {
			list = append(list, v[i])
		}
	}
	switch len(list) {
	case 2:
		sum := list[0].add(list[1])
		return point{sum.x / 2, sum.y / 2}
	case 3:
		return medianPoint(list[0], list[1], list[2])
	}
	// middle returns the average of the two numbers that are not the smallest and not the largest.
	middle := func(a, b, c, d int) int {
		return (min(max(a, b), max(c, d)) + max(min(a, b), min(c, d))) / 2
	}
	return point{middle(v[0].x, v[1].x, v[2].x, v[3].x), middle(v[0].y, v[1].y, v[2].y, v[3].y)}
}

// combineFieldVectors returns one vector for the four vectors of a macroblock in a field. It uses the vectors to the field that is
// more frequent. The second result is the number of vectors to the field with the other rows.
//
// Parameters:
//   - direction: 0 for the previous picture, and 1 for the next one.
func (d *decoder) combineFieldVectors(direction int) (v point, opposite int) {
	var selected [4]bool
	for i, at := range d.blockAt[:4] {
		if selected[i] = d.opposite[direction][at+d.halfLuma]; selected[i] {
			opposite++
		}
	}
	if opposite < 3 {
		for i := range selected {
			selected[i] = !selected[i]
		}
	}
	return combine(&d.vectors[direction], selected), opposite
}

// moveChromaBlocks predicts the chroma of a macroblock with four vectors.
//
// Parameters:
//   - direction: 0 for the previous picture, and 1 for the next one.
func (d *decoder) moveChromaBlocks(direction int) {
	if d.coding != twoFields && d.previous == nil {
		return
	}
	var v point
	toBottom, info, store := d.toBottom[direction], &d.information[d.position], &d.current.vectors[1][d.blockAt[0]+d.halfLuma]
	if d.coding != twoFields || !d.hasTwoReferences {
		var isInter [4]bool
		count := 0
		for i, at := range d.blockAt[:4] {
			if isInter[i] = !d.isIntraBlock[at]; isInter[i] {
				count++
			}
		}
		if count < 2 {
			*store, info.chroma = vector{}, vector{}
			return
		}
		v = combine(&d.vectors[direction], isInter)
	} else {
		var opposite int
		v, opposite = d.combineFieldVectors(direction)
		toBottom = d.isBottom != (opposite > 2)
	}
	if d.coding == twoFields && d.lacksReference(toBottom) {
		return
	}
	*store = v.vector()
	chroma := halveVector(v)
	info.chroma = chroma.vector()
	if d.hasFastChroma {
		chroma = roundVector(chroma, -1)
	}
	isOpposite := d.isBottom != toBottom
	if isOpposite {
		chroma = chroma.add(d.fieldBias())
	}
	source := d.referenceFor(direction, d.coding == twoFields && isOpposite)
	if source == nil {
		return
	}
	at := d.limitPosition(point{8*d.x + chroma.x>>2, 8*d.y + chroma.y>>2}, 1)
	d.moveChroma(&movement{reference: source, isBottom: toBottom}, 8*d.x, 8*d.y, at, chroma, 8)
	if d.coding == twoFields {
		d.opposite[direction][d.blockAt[4]+d.halfChroma] = isOpposite
		d.opposite[direction][d.blockAt[5]+d.halfChroma] = isOpposite
	}
}

// fieldChromaRows has the vertical vector of the chroma for the lower four bits of the vector of a field.
var fieldChromaRows = [16]int{0, 0, 1, 2, 4, 4, 5, 6, 2, 2, 3, 8, 6, 6, 7, 12}

// moveFrameChroma predicts the chroma of a macroblock in an interlaced frame that has more than one vector.
//
// Parameters:
//   - upper, lower: the directions for the first two blocks and for the others.
//   - average: refer to [movement].
func (d *decoder) moveFrameChroma(upper, lower int, average bool) {
	perField := d.hasFieldVector[d.blockAt[0]]
	for n := range 4 {
		direction := upper
		if n > 1 {
			direction = lower
		}
		source := d.referenceFor(direction, false)
		if source == nil {
			return
		}
		luma := d.vectors[direction][n]
		v := halveVector(luma)
		column, row := 8*d.x+n&1*4, 8*d.y+n>>1*4
		if perField {
			v.y = luma.y>>4*8 + fieldChromaRows[luma.y&15]
			row = 8*d.y + n>>1
		}
		at := d.limitPosition(point{column + v.x>>2, row + v.y>>2}, 1)
		d.moveChroma(&movement{reference: source, average: average, perField: perField}, column, row, at, v, 4)
	}
}
