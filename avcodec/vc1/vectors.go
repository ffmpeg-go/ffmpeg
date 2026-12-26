// Motion vectors of VC-1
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

// Ported to Go from libavcodec/vc1_pred.c and libavcodec/vc1_block.c in FFmpeg 9.1.

package vc1

import "github.com/avsuite-go/ffmpeg/avutil"

// vector is a motion vector in the tables of a picture. The unit is a quarter of a pixel.
type vector struct{ x, y int16 }

// point returns the vector for a calculation.
func (v vector) point() point { return point{int(v.x), int(v.y)} }

// point is a vector or a position.
type point struct{ x, y int }

// vector returns the vector for a table.
func (p point) vector() vector { return vector{int16(p.x), int16(p.y)} }

// add returns the sum of two vectors.
//
// Parameters:
//   - q: the other vector.
func (p point) add(q point) point { return point{p.x + q.x, p.y + q.y} }

// scale returns the vector multiplied by a number.
//
// Parameters:
//   - factor: the number.
func (p point) scale(factor int) point { return point{p.x * factor, p.y * factor} }

// distance returns the sum of the absolute differences between two vectors.
//
// Parameters:
//   - q: the other vector.
func (p point) distance(q point) int { return absolute(p.x-q.x) + absolute(p.y-q.y) }

// average returns the average of two vectors.
//
// Parameters:
//   - q: the other vector.
func (p point) average(q point) point { return point{(p.x + q.x + 1) >> 1, (p.y + q.y + 1) >> 1} }

// limit returns the nearest vector in a range.
//
// Parameters:
//   - least, most: the range.
func (p point) limit(least, most point) point {
	return point{min(max(p.x, least.x), most.x), min(max(p.y, least.y), most.y)}
}

// median returns the middle one of three numbers.
//
// Parameters:
//   - a, b, c: the numbers.
func median(a, b, c int) int { return max(min(a, b), min(max(a, b), c)) }

// medianPoint returns the median of three vectors.
//
// Parameters:
//   - a, b, c: the vectors.
func medianPoint(a, b, c point) point { return point{median(a.x, b.x, c.x), median(a.y, b.y, c.y)} }

// differenceBase has the smallest difference for each number of bits. The first index is 1 for the longer range.
var differenceBase = [2][9]int{{0, 1, 2, 4, 8, 16, 32, 64, 128}, {0, 1, 3, 7, 15, 31, 63, 127, 255}}

// readPart reads one of the two parts of a difference.
//
// Parameters:
//   - count: the number of bits. The last one is the sign.
//   - base: the smallest absolute value.
func (d *decoder) readPart(count, base int) int {
	bits := int(d.r.Bits(count))
	value := bits>>1 + base
	if bits&1 != 0 {
		return -value
	}
	return value
}

// readDifference reads the difference to the predicted vector in a progressive picture. The code also tells if the macroblock is an
// intra macroblock, and if it has coefficients.
func (d *decoder) readDifference() (difference point, isIntra, isCoded bool) {
	const hasCoefficients, explicit, intra = 37, 35, 36
	index := int(d.r.VLC(d.vectorVLC)) + 1
	if index >= hasCoefficients {
		isCoded, index = true, index-hasCoefficients
	}
	extra := -1
	if d.hasQuarters {
		extra = 0
	}
	switch index {
	case 0:
	case explicit:
		difference.x = int(d.r.Bits(d.rangeBitsX + extra))
		difference.y = int(d.r.Bits(d.rangeBitsY + extra))
	case intra:
		isIntra = true
	default:
		// read reads one part.
		read := func(size int) int {
			count := [6]int{0, 2, 3, 4, 5, 8}[size]
			if size == 5 {
				count += extra
			}
			if count == 0 {
				return differenceBase[1][size]
			}
			return d.readPart(count, differenceBase[1][size])
		}
		difference.x = read(index % 6)
		difference.y = read(index / 6)
	}
	return difference, isIntra, isCoded
}

// readFieldDifference reads the difference to the predicted vector in an interlaced picture. The second result selects the reference
// field that is less probable.
func (d *decoder) readFieldDifference() (difference point, isOther bool) {
	references, escape := 0, 71
	if d.hasTwoReferences {
		references, escape = 1, 125
	}
	longX, longY := d.differenceRange&1, d.differenceRange>>1&1
	index := int(d.r.VLC(d.fieldVectorVLC))
	if index == escape {
		difference = point{int(d.r.Bits(d.rangeBitsX)), int(d.r.Bits(d.rangeBitsY))}
		if d.hasTwoReferences {
			isOther = difference.y&1 != 0
			difference.y = (difference.y + difference.y&1) >> 1
		}
		return difference, isOther
	}
	if size := (index + 1) % 9; size != 0 {
		difference.x = d.readPart(size+longX, differenceBase[longX][size])
	}
	size := (index + 1) / 9
	if size > references {
		difference.y = d.readPart(size>>references+longY, differenceBase[longY][size>>references])
	}
	return difference, d.hasTwoReferences && size&1 != 0
}

// scaleVector changes the vector of an adjacent block, because it points to the other field.
//
// Parameters:
//   - v: the vector.
//   - direction: 0 for the previous picture, and 1 for the next one.
//   - toOpposite: true if the result points to the field with the other rows than the present field.
func (d *decoder) scaleVector(v point, direction int, toOpposite bool) point {
	isFirstBackward := d.kind == avutil.PictureB && !d.isSecondField && direction == 1
	scales, distance := &backwardScales, d.backwardDistance
	if !isFirstBackward {
		second := direction
		if d.isSecondField {
			second ^= 1
		}
		scales = &forwardScales[second]
		if d.kind != avutil.PictureB {
			distance = d.distance
		} else if direction == 0 {
			distance = d.forwardDistance
		}
	}
	distance = min(distance, 3)
	shift := uint(1)
	if d.hasQuarters {
		shift = 0
	}
	v = point{v.x >> shift, v.y >> shift}
	if toOpposite != isFirstBackward {
		near := int(scales.near[distance])
		return point{v.x * near >> 8 << shift, v.y * near >> 8 << shift}
	}
	// far scales one part of the vector for the longer distance.
	far := func(value, most, limit, offset int) int {
		size := absolute(value)
		switch {
		case size > most:
			return value
		case size < limit:
			return value * int(scales.far[distance]) >> 8
		case value < 0:
			return value*int(scales.farRest[distance])>>8 - offset
		}
		return value*int(scales.farRest[distance])>>8 + offset
	}
	bias := 0
	if d.isBottom && !d.toBottom[direction] {
		bias = 1
	}
	least, most := point{-d.rangeX, -d.rangeY/2 + bias}, point{d.rangeX - 1, d.rangeY/2 - 1 + bias}
	v.x = far(v.x, 255, int(scales.limitX[distance]), int(scales.offsetX[distance]))
	v.y = far(v.y, 63, int(scales.limitY[distance]), int(scales.offsetY[distance]))
	v = v.limit(least, most)
	return point{v.x << shift, v.y << shift}
}

// candidate is the vector of an adjacent block.
type candidate struct {
	point
	isValid    bool
	isOpposite bool // The vector points to the field with the other rows.
}

// candidate returns the vector of an adjacent block.
//
// Parameters:
//   - at: the index of the block.
//   - direction: 0 for the previous picture, and 1 for the next one.
//   - isValid: false if the block is not in the slice.
func (d *decoder) candidate(at, direction int, isValid bool) candidate {
	if !isValid || d.coding == twoFields && d.isIntraBlock[at] {
		return candidate{}
	}
	at += d.halfLuma
	return candidate{d.current.vectors[direction][at].point(), true, d.opposite[direction][at]}
}

// wrapVector returns the vector in the permitted range.
//
// Parameters:
//   - v: the vector.
//   - rangeY: the vertical range.
//   - bias: the vertical range moves by this number.
func (d *decoder) wrapVector(v point, rangeY, bias int) point {
	return point{
		(v.x+d.rangeX)&(2*d.rangeX-1) - d.rangeX,
		(v.y+rangeY-bias)&(2*rangeY-1) - rangeY + bias,
	}
}

// storeVector writes a vector to the tables.
//
// Parameters:
//   - n: the index of the block.
//   - direction: 0 for the previous picture, and 1 for the next one.
//   - v: the vector.
//   - isWhole: true to write the vector for all four blocks.
func (d *decoder) storeVector(n, direction int, v point, isWhole bool) {
	d.vectors[direction][n] = v
	table, at := d.current.vectors[direction], d.blockAt[n]+d.halfLuma
	table[at] = v.vector()
	if isWhole {
		table[at+1], table[at+d.blockStride], table[at+d.blockStride+1] = table[at], table[at], table[at]
	}
}

// predictVector calculates the vector of a block in a progressive picture or in a field.
//
// Parameters:
//   - n: the index of the block.
//   - difference: the difference to the prediction.
//   - isWhole: true if the macroblock has one vector.
//   - isOther: refer to readFieldDifference.
//   - direction: 0 for the previous picture, and 1 for the next one.
func (d *decoder) predictVector(n int, difference point, isWhole, isOther bool, direction int) {
	if !d.hasQuarters {
		difference = difference.scale(2)
	}
	isField := d.coding == twoFields
	at, stride := d.blockAt[n], d.blockStride
	hasAbove, hasLeft := !d.isFirstRow || n > 1, d.x > 0 || n&1 != 0
	hasCorner := hasAbove && (d.mbWidth > 1 || !isWhole && (!isField || hasLeft))
	above := d.candidate(at-stride, direction, hasAbove)
	corner := d.candidate(at-stride+d.cornerOffset(n, isWhole), direction, hasCorner)
	left := d.candidate(at-1, direction, hasLeft)

	valid, opposite := 0, 0
	for _, c := range []*candidate{&above, &corner, &left} {
		if c.isValid {
			valid++
			if c.isOpposite {
				opposite++
			}
		}
	}
	isOpposite := false
	if isField {
		if isOpposite = d.referenceIsOpposite; d.hasTwoReferences {
			isOpposite = (valid-opposite <= opposite) != isOther
		}
	}
	d.opposite[direction][at+d.halfLuma] = isOpposite
	d.toBottom[direction] = d.isBottom != isOpposite
	for _, c := range []*candidate{&above, &corner, &left} {
		if c.isValid && c.isOpposite != isOpposite {
			c.point = d.scaleVector(c.point, direction, isOpposite)
		}
	}

	var v point
	switch {
	case valid > 1:
		v = medianPoint(above.point, corner.point, left.point)
	case above.isValid:
		v = above.point
	case left.isValid:
		v = left.point
	case corner.isValid:
		v = corner.point
	}
	if !isField {
		least := -28
		if isWhole {
			least = -60
		}
		v = d.pullBack(v, point{64*d.x + n&1*32, 64*d.y + n>>1*32}, least, 64)
	}
	if (!isField || d.kind != avutil.PictureB) && above.isValid && left.isValid {
		v = d.selectVector(v, &above, &left, at)
	}
	rangeY, bias := d.rangeY, 0
	if isField && d.hasTwoReferences {
		rangeY >>= 1
	}
	if isField && d.isBottom && !d.toBottom[direction] {
		bias = 1
	}
	d.storeVector(n, direction, d.wrapVector(v.add(difference), rangeY, bias), isWhole)
	if isWhole {
		table, at := d.opposite[direction], at+d.halfLuma
		table[at+1], table[at+stride], table[at+stride+1] = isOpposite, isOpposite, isOpposite
	}
}

// cornerOffset returns the distance from the block above to the third block for the prediction.
//
// Parameters: refer to predictVector.
func (d *decoder) cornerOffset(n int, isWhole bool) int {
	isLast := d.x == d.mbWidth-1
	switch {
	case isWhole && !isLast:
		return 2
	case isWhole && d.coding == twoFields && d.hasMixedVectors:
		return -2
	case isWhole:
		return -1
	case n == 0 && d.x == 0 && d.isNewRuntime, n == 1 && !isLast, n == 2:
		return 1
	case n == 0 && d.x == 0:
		return 2*d.mbWidth - d.blockStride - 1 // An error of the first encoder.
	}
	return -1
}

// pullBack moves a vector that points too far outside of the picture.
//
// Parameters:
//   - v: the vector.
//   - at: the position of the block.
//   - least: the smallest position.
//   - size: the size of a macroblock.
func (d *decoder) pullBack(v, at point, least, size int) point {
	return v.add(at).limit(point{least, least}, point{d.mbWidth*size - 4, d.mbHeight*size - 4}).add(at.scale(-1))
}

// selectVector reads which adjacent block predicts the vector if the two are very different from the usual prediction.
//
// Parameters:
//   - v: the usual prediction.
//   - above, left: the vectors of the adjacent blocks.
//   - at: the index of the block.
func (d *decoder) selectVector(v point, above, left *candidate, at int) point {
	const most = 32
	// distance returns the difference between the prediction and an adjacent block.
	distance := func(c *candidate, block int) int {
		if d.isIntraBlock[block] {
			return v.distance(point{})
		}
		return v.distance(c.point)
	}
	if distance(above, at-d.blockStride) <= most && distance(left, at-1) <= most {
		return v
	}
	if d.r.Flag() {
		return above.point
	}
	return left.point
}

// frameSpan tells to which blocks a vector of an interlaced frame belongs.
type frameSpan uint8

// These are the values of [frameSpan].
const (
	spanBlock      frameSpan = iota
	spanMacroblock           // The macroblock has one vector.
	spanField                // Each field has one vector.
)

// predictFrameVector calculates the vector of a block in an interlaced frame.
//
// Parameters:
//   - n: the index of the block.
//   - difference: the difference to the prediction.
//   - span: tells to which blocks the vector belongs.
//   - direction: 0 for the previous picture, and 1 for the next one.
func (d *decoder) predictFrameVector(n int, difference point, span frameSpan, direction int) {
	var a, b, c candidate
	table, stride := d.current.vectors[direction], d.blockStride
	at := d.blockAt[n]
	isField := d.hasFieldVector[at]
	// get returns the vector of an adjacent block. A block with one vector for its frame uses the average of the two fields.
	get := func(block, otherField int) candidate {
		v := table[block].point()
		if d.hasFieldVector[block] && !isField {
			v = v.average(table[otherField].point())
		}
		return candidate{point: v, isValid: true}
	}
	if d.x > 0 || n&1 != 0 {
		if n&1 != 0 || d.information[d.position-1].intra == 0 {
			other := stride
			if n > 1 {
				other = -stride
			}
			a = get(at-1, at-1+other)
		}
	}
	switch {
	case n > 1 && !isField:
		b = candidate{point: table[d.blockAt[1]].point(), isValid: true}
		c = candidate{point: table[d.blockAt[0]].point(), isValid: true}
	case !d.isFirstRow:
		// In a macroblock with vectors for the fields, the upper blocks have the vector of the top field.
		row := d.blockAt[0] - 2*stride
		// find returns the vector of the macroblock above that contains a column.
		find := func(position, column int) candidate {
			if d.information[position].intra != 0 {
				return candidate{}
			}
			lower, upper := row+stride+column, row+column
			if d.hasFieldVector[lower] && isField && n < 2 {
				return get(upper, lower)
			}
			return get(lower, upper)
		}
		above := d.position - d.mbStride
		b = find(above, n&1)
		switch {
		case d.mbWidth == 1:
		case d.x < d.mbWidth-1:
			c = find(above+1, 2)
		case d.information[above+1].intra == 0:
			c = find(above-1, -1)
		}
	}
	v := selectFrameVector(&a, &b, &c, isField, d.mbWidth == 1)
	d.storeVector(n, direction, d.wrapVector(v.add(difference), d.rangeY, 0), span == spanMacroblock)
	if span == spanField {
		table[at+1] = table[at]
		d.vectors[direction][n+1] = d.vectors[direction][n]
	}
}

// selectFrameVector returns the prediction from three adjacent blocks.
//
// Parameters:
//   - a, b, c: the vectors of the blocks to the left, above, and at the corner.
//   - isField: true if the present block has a vector for one field.
//   - isNarrow: true if the picture has only one column of macroblocks.
func selectFrameVector(a, b, c *candidate, isField, isNarrow bool) point {
	if isNarrow && !isField {
		return b.point
	}
	var usable [3]*candidate
	list := usable[:0]
	opposite := 0
	for _, v := range []*candidate{a, b, c} {
		if !v.isValid {
			continue
		}
		if v.isOpposite = v.y&4 != 0; v.isOpposite {
			opposite++
		}
		list = append(list, v)
	}
	switch {
	case len(list) == 0:
		return point{}
	case len(list) == 1:
		return list[0].point
	case !isField, len(list) == 3 && opposite%3 == 0:
		return medianPoint(a.point, b.point, c.point)
	}
	// The vectors to the same field have priority.
	wantsOpposite := 2*opposite > len(list)
	if len(list) == 3 {
		list = list[:2] // One of the first two always has the correct field, or the second is the substitute.
		if list[0].isOpposite != wantsOpposite {
			return list[1].point
		}
		return list[0].point
	}
	for _, v := range list {
		if v.isOpposite == wantsOpposite {
			return v.point
		}
	}
	return list[len(list)-1].point
}

// scaleDirect calculates a vector of a B-picture from the vector of the next picture.
//
// Parameters:
//   - v: the vector.
//   - direction: 0 for the vector to the previous picture, and 1 for the vector to the next one.
func (d *decoder) scaleDirect(v vector, direction int) point {
	fraction := d.timeFraction - 256*direction
	// scale calculates one part.
	scale := func(value int16) int {
		if d.hasQuarters {
			return (int(value)*fraction + 128) >> 8
		}
		return 2 * ((int(value)*fraction + 255) >> 9)
	}
	return point{scale(v.x), scale(v.y)}
}

// directions tells which references a macroblock of a B-picture has.
type directions uint8

// These are the values of [directions].
const (
	backward directions = iota
	forward
	interpolated // The prediction is the average of the two references.
	direct       // The same, and the vectors are from the next picture.
)

// index returns the direction for the tables: 0 for the previous picture, and 1 for the next one.
func (k directions) index() int {
	if k == backward {
		return 1
	}
	return 0
}

// predictBackwardVectors calculates the vectors of a macroblock in a progressive B-picture.
//
// Parameters:
//   - differences: the differences to the predictions.
//   - kind: the references.
func (d *decoder) predictBackwardVectors(differences [2]point, kind directions) {
	at := d.blockAt[0]
	source := d.next.vectors[1][at]
	least := point{-60 - 64*d.x, -60 - 64*d.y}
	most := point{64*d.mbWidth - 4 - 64*d.x, 64*d.mbHeight - 4 - 64*d.y}
	for direction := range 2 {
		d.vectors[direction][0] = d.scaleDirect(source, direction).limit(least, most)
		if kind == interpolated || kind != direct && direction == kind.index() {
			difference := differences[direction]
			if !d.hasQuarters {
				difference = difference.scale(2)
			}
			d.vectors[direction][0] = d.wrapVector(d.predictFromMacroblocks(direction).add(difference), d.rangeY, 0)
		}
		d.current.vectors[direction][at] = d.vectors[direction][0].vector()
	}
}

// predictFromMacroblocks predicts a vector of a progressive B-picture from the adjacent macroblocks.
//
// Parameters:
//   - direction: 0 for the previous picture, and 1 for the next one.
func (d *decoder) predictFromMacroblocks(direction int) (v point) {
	table, at := d.current.vectors[direction], d.blockAt[0]
	var left point
	if d.x > 0 {
		left = table[at-2].point()
	}
	v = left
	if !d.isFirstRow {
		row := at - 2*d.blockStride
		offset := 2
		if d.x == d.mbWidth-1 {
			offset = -2
		}
		if v = table[row].point(); d.mbWidth > 1 {
			v = medianPoint(v, table[row+offset].point(), left)
		}
	}
	size := 32
	if d.profile == profileAdvanced {
		size = 64
	}
	return d.pullBack(v, point{d.x * size, d.y * size}, 4-size, size)
}

// predictFieldVectors calculates the vectors of a block or of a macroblock in a field of a B-picture.
//
// Parameters:
//   - n: the index of the block.
//   - differences, isOther: refer to readFieldDifference.
//   - isWhole: true if the macroblock has one vector for each direction.
//   - kind: the references.
func (d *decoder) predictFieldVectors(n int, differences [2]point, isOther [2]bool, isWhole bool, kind directions) {
	switch kind {
	case direct:
		d.predictDirectFields()
	case interpolated:
		d.predictVector(0, differences[0], true, isOther[0], 0)
		d.predictVector(0, differences[1], true, isOther[1], 1)
	default:
		direction := kind.index()
		d.predictVector(n, differences[direction], isWhole, isOther[direction], direction)
		if isWhole || n == 3 {
			// The other direction gets its prediction for the subsequent macroblocks.
			d.predictVector(0, differences[1-direction], true, false, 1-direction)
		}
	}
}

// predictDirectFields calculates the vectors of a macroblock from the next picture.
func (d *decoder) predictDirectFields() {
	at := d.blockAt[0] + d.halfLuma
	isOpposite := false
	for direction := range 2 {
		d.vectors[direction][0] = point{}
	}
	if !d.next.isIntra[d.position+d.halfMacroblocks] {
		opposite := 0
		for _, block := range d.blockAt[:4] {
			if d.nextOpposite[0][block+d.halfLuma] {
				opposite++
			}
		}
		isOpposite = opposite > 2
		for direction := range 2 {
			d.vectors[direction][0] = d.scaleDirect(d.next.vectors[1][at], direction)
		}
	}
	for direction := range 2 {
		d.toBottom[direction] = d.isBottom != isOpposite
		d.storeVector(0, direction, d.vectors[direction][0], true)
		for _, block := range d.blockAt[:4] {
			d.opposite[direction][block+d.halfLuma] = isOpposite
		}
	}
}
