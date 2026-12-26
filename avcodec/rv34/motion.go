// Motion of RealVideo 3 and 4
// Copyright (c) 2007 Mike Melanson, Konstantin Shishkov
// Copyright (c) 2008 Konstantin Shishkov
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

// Ported to Go from libavcodec/rv34.c and libavcodec/rv40dsp.c in FFmpeg 9.1.

package rv34

import (
	"github.com/avsuite-go/ffmpeg/avcodec/blocks"
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// vector is a motion vector. The unit is a third of a pixel in RealVideo 3, and a quarter of a pixel in RealVideo 4.
type vector struct{ x, y int16 }

// add returns the sum of two vectors.
//
// Parameters:
//   - w: the other vector.
func (v vector) add(w vector) vector { return vector{v.x + w.x, v.y + w.y} }

// median returns the median of three vectors for each direction.
//
// Parameters:
//   - a, b, c: the vectors.
func median(a, b, c vector) vector {
	return vector{
		int16(blocks.Median(int(a.x), int(b.x), int(c.x))), int16(blocks.Median(int(a.y), int(b.y), int(c.y))),
	}
}

// point is a position or a size in pixels, or a part of a pixel.
type point struct{ x, y int }

// motion is a motion vector that is ready for the prediction.
type motion struct {
	luma, chroma         point // The full pixels.
	lumaPart, chromaPart point // The remaining parts. The unit for the chroma is an eighth of a pixel.
}

// weights has the influence of the two references on a B-picture. The unit is 1/16384.
type weights struct {
	last, next int32 // The factors for the vectors.
	isSame     bool  // The references have the same influence.
	isShort    bool  // The unit of the factors for the pixels is 1/32. If not, there is a different rounding.
}

// set calculates the factors.
//
// Parameters:
//   - time: the time of the B-picture.
//   - last, next: the times of the references.
func (w *weights) set(time, last, next int) {
	distance := func(a, b int) int32 { return int32((a - b) & 0x1fff) }
	const half = 1 << 13
	*w = weights{last: half, next: half, isSame: true}
	if whole := distance(next, last); whole != 0 {
		w.last, w.next = distance(time, last)<<14/whole, distance(next, time)<<14/whole
		w.isSame, w.isShort = w.last == half, (w.last|w.next)&511 == 0
	}
}

// mix writes the weighted mean of two blocks.
//
// Parameters:
//   - dst: gets the block.
//   - a, b: the predictions from the last reference and from the next one.
//   - stride: the distance between two rows in the three blocks.
//   - size: the number of columns and rows.
func (w *weights) mix(dst, a, b []byte, stride, size int) {
	// The reference that is nearer to the picture has the larger influence.
	fa, fb := uint32(w.next), uint32(w.last)
	for y := range size {
		out, a, b := dst[y*stride:][:size], a[y*stride:][:size], b[y*stride:][:size]
		if w.isShort {
			fa, fb := fa>>9, fb>>9
			for x := range out {
				out[x] = byte((fa*uint32(a[x]) + fb*uint32(b[x]) + 16) >> 5)
			}
			continue
		}
		for x := range out {
			out[x] = byte((fa*uint32(a[x])>>9 + fb*uint32(b[x])>>9 + 16) >> 5)
		}
	}
}

// vectorCounts has the number of vectors in the stream for each type of macroblock.
var vectorCounts = [kindCount]int{
	kindWhole: 1, kindQuarters: 4, kindForward: 1, kindBackward: 1, kindRows: 2, kindColumns: 2, kindBoth: 2, kindMixed: 1,
}

// readMotion reads the vectors of a macroblock and predicts its pixels.
func (d *decoder) readMotion() error {
	d.changes = [4]vector{}
	for i := range vectorCounts[d.kind] {
		x, isWide := d.r.SignedInterleaved()
		y, isHigh := d.r.SignedInterleaved()
		if !isWide || !isHigh {
			return picture.Invalid("motion vector")
		}
		d.changes[i] = vector{int16(x), int16(y)}
	}
	whole, wide, high, quarter := point{2, 2}, point{2, 1}, point{1, 2}, point{1, 1}
	switch d.kind {
	case kindIntra4, kindIntra16:
		d.setVectors(0, point{}, whole, vector{})
	case kindSkipped, kindDirect:
		if d.kind == kindSkipped && d.picture != avutil.PictureB {
			d.setVectors(0, point{}, whole, vector{})
			d.move(0, point{}, whole)
			return nil
		}
		d.moveDirect()
	case kindWhole, kindMixed:
		d.setVectors(0, point{}, whole, d.predictVector(point{}, 2).add(d.changes[0]))
		d.move(0, point{}, whole)
	case kindForward, kindBackward:
		direction := 0
		if d.kind == kindBackward {
			direction = 1
		}
		if d.isOld {
			// The prediction uses the forward vectors for the two directions.
			v := d.predictVector(point{}, 2).add(d.changes[0])
			d.setVectors(0, point{}, whole, v)
			d.setVectors(1, point{}, whole, v)
		} else {
			d.setVectors(direction, point{}, whole, d.predictForward(direction).add(d.changes[0]))
			d.setVectors(1-direction, point{}, whole, vector{})
		}
		d.move(direction, point{}, whole)
	case kindRows:
		d.moveParts(wide, point{0, 0}, point{0, 1})
	case kindColumns:
		d.moveParts(high, point{0, 0}, point{1, 0})
	case kindQuarters:
		d.moveParts(quarter, point{0, 0}, point{1, 0}, point{0, 1}, point{1, 1})
	case kindBoth:
		for direction := range 2 {
			d.setVectors(direction, point{}, whole, d.predictForward(direction).add(d.changes[direction]))
		}
		d.moveTwo(true, whole, point{})
	}
	return nil
}

// moveParts calculates the vectors of the parts of a macroblock and predicts the pixels.
//
// Parameters:
//   - size: the size of a part in units of 8x8 pixels.
//   - parts: the positions of the parts in the same unit.
func (d *decoder) moveParts(size point, parts ...point) {
	for i, at := range parts {
		d.setVectors(0, at, size, d.predictVector(at, size.x).add(d.changes[i]))
	}
	for _, at := range parts {
		d.move(0, at, size)
	}
}

// moveDirect predicts a macroblock of a B-picture without vectors in the stream. The vectors come from the next reference.
func (d *decoder) moveDirect() {
	next := d.next.kinds[d.index()]
	t := kindTraits[next]
	whole := point{2, 2}
	if t&(isIntra|hasNoTexture) != 0 {
		d.setVectors(0, point{}, whole, vector{})
		d.setVectors(1, point{}, whole, vector{})
	} else {
		scale := func(v int16, factor int32) int16 { return int16((int32(v)*factor + 1<<13) >> 14) }
		for i := range 4 {
			at := d.vectorIndex(d.x, d.y) + i&1 + i>>1*d.vectorStride
			v := d.next.vectors[0][at]
			d.current.vectors[0][at] = vector{scale(v.x, d.weights.last), scale(v.y, d.weights.last)}
			d.current.vectors[1][at] = vector{scale(v.x, -d.weights.next), scale(v.y, -d.weights.next)}
		}
	}
	if t&isDivided != 0 {
		d.moveTwo(false, point{1, 1}, point{0, 0}, point{1, 0}, point{0, 1}, point{1, 1})
	} else {
		d.moveTwo(false, whole, point{})
	}
	d.setVectors(0, point{}, whole, vector{}) // The loop filter and the predictions do not use the vectors.
}

// vectorIndex returns the index of the first block of a macroblock in the lists of the motion vectors. There is one more column before
// the picture, which is always zero.
//
// Parameters:
//   - x, y: the position of the macroblock.
func (d *decoder) vectorIndex(x, y int) int { return 1 + 2*x + 2*y*d.vectorStride }

// setVectors changes the motion vectors of a part of the macroblock.
//
// Parameters:
//   - direction: 0 for the last reference, and 1 for the next one.
//   - at: the position of the part in units of 8x8 pixels.
//   - size: its size in the same unit.
//   - v: the vector.
func (d *decoder) setVectors(direction int, at, size point, v vector) {
	index := d.vectorIndex(d.x, d.y) + at.x + at.y*d.vectorStride
	for range size.y {
		row := d.current.vectors[direction][index:][:size.x]
		for x := range row {
			row[x] = v
		}
		index += d.vectorStride
	}
}

// predictVector returns the prediction of a motion vector for the last reference from its neighbors.
//
// Parameters:
//   - at: the position of the part in units of 8x8 pixels.
//   - width: the width of the part in the same unit.
func (d *decoder) predictVector(at point, width int) vector {
	list, index := d.current.vectors[0], d.vectorIndex(d.x, d.y)+at.x+at.y*d.vectorStride
	position := inside + at.x + at.y*neighborColumns
	hasLeft, hasAbove := d.neighbors[position-1] != 0, d.neighbors[position-neighborColumns] != 0
	var a, b, c vector
	if hasLeft {
		a = list[index-1]
	}
	if b = a; hasAbove {
		b = list[index-d.vectorStride]
	}
	corner := width // The third block is above to the right of the part. For the last quarter, it is above to the left.
	if at == (point{1, 1}) {
		corner = -1
	}
	// In RealVideo 3, the parts of a macroblock at the left edge can use the block above to the left.
	mayUseLeft := hasLeft || d.isOld && d.picture != avutil.PictureB
	switch {
	case d.neighbors[position-neighborColumns+corner] != 0:
		c = list[index-d.vectorStride+corner]
	case hasAbove && mayUseLeft:
		c = list[index-d.vectorStride-1]
	default:
		c = a
	}
	return median(a, b, c)
}

// predictForward returns the prediction of a motion vector in a B-picture of RealVideo 4. It uses only the neighbors that have a vector
// for the same reference.
//
// Parameters:
//   - direction: refer to [decoder.setVectors].
func (d *decoder) predictForward(direction int) vector {
	list, index := d.current.vectors[direction], d.vectorIndex(d.x, d.y)
	needed := usesPrevious
	if direction == 1 {
		needed = usesNext
	}
	var found [3]vector
	count := 0
	add := func(neighbor, offset int) bool {
		if d.neighbors[neighbor]&needed == 0 {
			return false
		}
		found[count] = list[index+offset]
		count++
		return true
	}
	add(left, -1)
	add(above, -d.vectorStride)
	// The block above to the left replaces the one to the right only at the right edge of the picture.
	if !(d.neighbors[above] != 0 && add(aboveRight, 2-d.vectorStride)) && d.x+1 == d.mbWidth {
		add(aboveLeft, -1-d.vectorStride)
	}
	if count == 2 {
		mean := func(a, b int16) int16 { return int16((int(a) + int(b)) / 2) }
		return vector{mean(found[0].x, found[1].x), mean(found[0].y, found[1].y)}
	}
	if count == 3 {
		return median(found[0], found[1], found[2])
	}
	return found[0]
}

// move predicts a part of the macroblock from one reference.
//
// Parameters: refer to [decoder.setVectors].
func (d *decoder) move(direction int, at, size point) {
	var dst [3][]byte
	for i := range dst {
		dst[i], _ = d.target(i)
	}
	d.predict(&dst, blocks.Put, direction, at, size)
}

// moveTwo predicts parts of the macroblock from the two references.
//
// Parameters:
//   - isEqual: the references have the same influence. If not, the influence depends on their distance.
//   - size, parts: refer to [decoder.moveParts].
func (d *decoder) moveTwo(isEqual bool, size point, parts ...point) {
	var dst [3][]byte
	for i := range dst {
		dst[i], _ = d.target(i)
	}
	if isEqual || d.isOld || d.weights.isSame {
		for _, at := range parts {
			d.predict(&dst, blocks.Put, 0, at, size)
			d.predict(&dst, blocks.Average, 1, at, size)
		}
		return
	}
	// The planes are adjacent in the memory for the two predictions. The chroma has less columns than a row.
	var mixed [2][3][]byte
	for direction := range mixed {
		for i := range dst {
			mixed[direction][i] = d.mixed[direction][i*macroblockSize:]
		}
		for _, at := range parts {
			d.predict(&mixed[direction], blocks.Put, direction, at, size)
		}
	}
	for i := range dst {
		_, stride := d.target(i)
		d.weights.mix(dst[i], mixed[0][i], mixed[1][i], stride, macroblockSize>>min(i, 1))
	}
}

// predict predicts a part of the macroblock from one reference.
//
// Parameters:
//   - dst: gets the pixels. The planes start at the macroblock and have the strides of the picture.
//   - mode: how to write the result.
//   - direction, at, size: refer to [decoder.setVectors].
func (d *decoder) predict(dst *[3][]byte, mode blocks.Mode, direction int, at, size point) {
	reference := d.last
	if direction == 1 {
		reference = d.next
	}
	v := d.current.vectors[direction][d.vectorIndex(d.x, d.y)+at.x+at.y*d.vectorStride]
	m := d.split(v)
	// The filters operate on squares. A part that is not a square has two of them.
	square := min(size.x, size.y)
	for y := at.y; y < at.y+size.y; y += square {
		for x := at.x; x < at.x+size.x; x += square {
			d.predictSquare(dst, mode, reference, &m, point{x, y}, square)
		}
	}
}

// predictSquare predicts 16x16 or 8x8 pixels of the luma, and the same area of the chroma.
//
// Parameters:
//   - dst, mode: refer to [decoder.predict].
//   - reference: the source.
//   - m: the motion.
//   - at: the position in units of 8x8 pixels.
//   - count: the number of columns and rows in the same unit.
func (d *decoder) predictSquare(dst *[3][]byte, mode blocks.Mode, reference *shown, m *motion, at point, count int) {
	p, size := &reference.planes[0], 8*count
	x, y := 16*d.x+8*at.x+m.luma.x, 16*d.y+8*at.y+m.luma.y
	out, copied := dst[0][8*(at.y*p.Stride+at.x):], blocks.HalfPels[mode][2-count][0]
	part := m.lumaPart
	switch {
	case part == (point{}):
		src, _ := p.Block(x, y, size, size, d.spare, p.Stride)
		copied.Best(out, src, p.Stride, size)
	default:
		// The filters read two pixels before the block and three pixels after it.
		src, _ := p.Block(x-2, y-2, size+5, size+5, d.spare, p.Stride)
		result := out
		if mode == blocks.Average {
			result = d.middle[macroblockSize:] // The method moveBoth uses the first columns of this memory.
		}
		switch {
		case part.y == 0:
			blocks.Interpolator.Best(result, src[2*p.Stride:], p.Stride, p.Stride, 1, size, size, &d.taps[part.x])
		case part.x == 0:
			blocks.Interpolator.Best(result, src[2:], p.Stride, p.Stride, p.Stride, size, size, &d.taps[part.y])
		default:
			d.moveBoth(d, result, src, p.Stride, size, part)
		}
		if mode == blocks.Average {
			copied.Best(out, result, p.Stride, size)
		}
	}

	size /= 2
	x, y = 8*d.x+4*at.x+m.chroma.x, 8*d.y+4*at.y+m.chroma.y
	average := 0
	if mode == blocks.Average {
		average = 1
	}
	round := d.bias[m.chromaPart.y>>1][m.chromaPart.x>>1]
	for i := 1; i < 3; i++ {
		p := &reference.planes[i]
		src, _ := p.Block(x, y, size+1, size+1, d.spare, p.Stride)
		blocks.EighthPels[average][2-count].Best(dst[i][4*(at.y*p.Stride+at.x):], src, p.Stride, m.chromaPart.x, m.chromaPart.y, round)
	}
}

// findEdges returns the luma blocks for which the motion is different from the motion of the block above or to the left.
func (d *decoder) findEdges() uint16 {
	list, stride := d.current.vectors[0], d.vectorStride
	isDifferent := func(a, b vector) bool {
		x, y := int(a.x)-int(b.x), int(a.y)-int(b.y)
		return x < -3 || x > 3 || y < -3 || y > 3
	}
	var rows, columns uint16
	for y := range 2 {
		for x := range 2 {
			at := d.vectorIndex(d.x, d.y) + x + y*stride
			if (x > 0 || d.x > 0) && isDifferent(list[at], list[at-1]) {
				columns |= 0x11 << (8*y + 2*x)
			}
			if (y > 0 || !d.isFirstRow) && isDifferent(list[at], list[at-stride]) {
				rows |= 0x03 << (8*y + 2*x)
			}
		}
	}
	if d.isOld {
		// The filter operates on the blocks on the two sides of an edge.
		columns |= columns & 0x4444 >> 1
		rows |= rows & 0x0f00 >> 4
		if d.x > 0 {
			d.edges[d.index()-1] |= columns & 0x1111 << 3
		}
		if !d.isFirstRow {
			d.edges[d.index()-d.mbWidth] |= rows & 0x000f << 12
		}
	}
	return rows | columns
}
