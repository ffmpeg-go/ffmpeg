// Motion of the macroblocks
// Copyright (c) 2000, 2001 Fabrice Bellard
// Copyright (c) 2002-2004 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libavcodec/mpegvideo_motion.c and libavcodec/h263.c in FFmpeg 9.1.

package mpegdec

import (
	"github.com/avsuite-go/ffmpeg/avcodec/blocks"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// predict makes the prediction of the current macroblock from the other pictures.
func (d *decoder) predict() {
	mode := blocks.Put
	if d.roundsDown && d.picture != avutil.PictureB {
		mode = blocks.PutNoRound
	}
	if d.forward {
		d.self.move(0, d.previous, mode)
		mode = blocks.Average
	}
	if d.backward {
		d.self.move(1, d.next, mode)
	}
}

// move implements [format].
func (d *decoder) move(direction int, reference *shown, mode blocks.Mode) {
	vectors := &d.vectors[direction]
	switch {
	case d.overlaps && d.picture != avutil.PictureB:
		d.moveOverlapped(reference, mode)
	case d.parts == kindFour:
		var sum point
		for n, v := range vectors {
			d.moveLuma8(reference, mode, n, v, d.pixels(0, 8*(n&1), 8*(n>>1)))
			sum = sum.add(v)
		}
		d.moveChroma(reference, mode, sum)
	case d.parts == kindField:
		for i := range 2 {
			d.moveField(reference, mode, i, d.fields[direction][i], vectors[i])
		}
	default:
		v := vectors[0]
		at, half := point{16*d.x + v.x>>1, 16*d.y + v.y>>1}, v.x&1+v.y&1<<1
		d.moveBlock(reference, 0, mode, blocks.Size16, at, half, 16)
		d.limitChroma(reference, d.isOutside(reference, at, point{half & 1, half >> 1}, 16))
		half |= v.y&2 | v.x&2>>1
		at = point{at.x >> 1, at.y >> 1}
		d.moveBlock(reference, 1, mode, blocks.Size8, at, half, 8)
		d.moveBlock(reference, 2, mode, blocks.Size8, at, half, 8)
	}
}

// pixels returns the pixels of the current macroblock.
//
// Parameters:
//   - plane: the number of the plane.
//   - x, y: the position in the macroblock.
func (d *decoder) pixels(plane, x, y int) []byte {
	p := &d.current.planes[plane]
	size := 16
	if plane > 0 {
		size = 8
	}
	return p.Pix[(size*d.y+y)*p.Stride+size*d.x+x:]
}

// moveBlock predicts the pixels of the current macroblock in one plane.
//
// Parameters:
//   - reference: the picture from which the pixels come.
//   - plane: the number of the plane.
//   - mode: how to write the result.
//   - size: the width, as the index in [blocks.HalfPels].
//   - at: the position in the reference in full pixels.
//   - half: the half pixels. Refer to [blocks.HalfPels].
//   - height: the number of rows.
func (d *decoder) moveBlock(reference *shown, plane int, mode blocks.Mode, size int, at point, half, height int) {
	p := &reference.planes[plane]
	src, stride := p.Block(at.x, at.y, 16>>size+half&1, height+half>>1, d.spare, p.Stride)
	blocks.HalfPels[mode][size][half].Best(d.pixels(plane, 0, 0), src, stride, height)
}

// limit limits the position of a block to the area near the picture. There are no parts of pixels at the last position.
//
// Parameters:
//   - at: the position in full pixels.
//   - part: the parts of a pixel.
//   - size: the size of a macroblock in this plane.
func (d *decoder) limit(at, part point, size int) (point, point) {
	right, bottom := d.width*size/16, d.height*size/16
	at = point{min(max(at.x, -size), right), min(max(at.y, -size), bottom)}
	if at.x == right {
		part.x = 0
	}
	if at.y == bottom {
		part.y = 0
	}
	return at, part
}

// moveLuma8 predicts one block of the luma.
//
// Parameters:
//   - reference, mode: refer to [decoder.moveBlock].
//   - n: the number of the block.
//   - v: the vector.
//   - dst: gets the pixels. The distance between two rows is that of the plane.
func (d *decoder) moveLuma8(reference *shown, mode blocks.Mode, n int, v point, dst []byte) {
	at, half := d.limit(point{16*d.x + 8*(n&1) + v.x>>1, 16*d.y + 8*(n>>1) + v.y>>1}, point{v.x & 1, v.y & 1}, 16)
	p := &reference.planes[0]
	src, stride := p.Block(at.x, at.y, 8+half.x, 8+half.y, d.spare, p.Stride)
	blocks.HalfPels[mode][blocks.Size8][half.x+2*half.y].Best(dst, src, stride, 8)
}

// isOutside tells if a part of a macroblock of the luma is outside of the reference.
//
// Parameters:
//   - reference: the reference.
//   - at: the position in full pixels.
//   - part: the parts of a pixel.
//   - height: the number of rows. It is 8 if the position is in a field.
func (d *decoder) isOutside(reference *shown, at, part point, height int) bool {
	p := &reference.planes[0]
	return at.x < 0 || at.y < 0 || at.x+16+part.x > p.Width || at.y+height+part.y > p.Height*height/16
}

// limitChroma sets the size of the chroma planes of a reference. Usually, a reference has the size of all macroblocks. But some
// encoders use copies of the last pixels in the size of the picture. FFmpeg then also uses the pixels after them if the luma is in
// the picture.
//
// Parameters:
//   - reference: the reference.
//   - isOutside: a part of the luma is outside of the picture, or the chroma does not depend on the position of the luma.
func (d *decoder) limitChroma(reference *shown, isOutside bool) {
	width, height := 8*d.mbWidth, 8*d.mbHeight
	if d.hasRealEdges && isOutside {
		width, height = d.width/2, d.height/2
	}
	for i := 1; i < 3; i++ {
		reference.planes[i].Width, reference.planes[i].Height = width, height
	}
}

// chromaRounds gives the result of a division by 8 for each remainder of a division by 16. The number of blocks is 4, and the
// chroma has half the size.
var chromaRounds = [16]int{0, 0, 0, 1, 1, 1, 1, 1, 0, 0, 0, 0, 0, 0, 1, 1}

// moveChroma predicts the chroma of a macroblock with four vectors.
//
// Parameters:
//   - reference, mode: refer to [decoder.moveBlock].
//   - sum: the sum of the vectors.
func (d *decoder) moveChroma(reference *shown, mode blocks.Mode, sum point) {
	v := point{chromaRounds[sum.x&15] + sum.x>>3, chromaRounds[sum.y&15] + sum.y>>3}
	at, half := d.limit(point{8*d.x + v.x>>1, 8*d.y + v.y>>1}, point{v.x & 1, v.y & 1}, 8)
	d.limitChroma(reference, true)
	d.moveBlock(reference, 1, mode, blocks.Size8, at, half.x+2*half.y, 8)
	d.moveBlock(reference, 2, mode, blocks.Size8, at, half.x+2*half.y, 8)
}

// fieldMove tells how to predict a block in one field.
type fieldMove struct {
	reference      *shown
	mode           blocks.Mode
	target, source int // The numbers of the fields in the current picture and in the reference.
}

// block returns the pixels of the reference in a field and the distance between two rows of the field.
//
// Parameters:
//   - spare: refer to [blocks.Plane.Block].
//   - plane: the number of the plane.
//   - at: the position in the field.
//   - width, height: the size.
func (m *fieldMove) block(spare []byte, plane int, at point, width, height int) ([]byte, int) {
	p := &m.reference.planes[plane]
	src, stride := p.Block(at.x, 2*at.y, width, 2*height, spare, p.Stride)
	return src[m.source*stride:], 2 * stride
}

// moveField predicts one field of a macroblock.
//
// Parameters:
//   - reference, mode: refer to [decoder.moveBlock].
//   - target, source: refer to [fieldMove].
//   - v: the vector.
func (d *decoder) moveField(reference *shown, mode blocks.Mode, target, source int, v point) {
	m := &fieldMove{reference, mode, target, source}
	at, half := point{16*d.x + v.x>>1, 8*d.y + v.y>>1}, v.x&1+v.y&1<<1
	src, stride := m.block(d.spare, 0, at, 16+half&1, 8+half>>1)
	blocks.HalfPels[mode][blocks.Size16][half].Best(d.pixels(0, 0, target), src, stride, 8)

	isOutside := d.isOutside(reference, at, point{half & 1, half >> 1}, 8)
	half |= v.y&2 | v.x&2>>1
	at = point{at.x >> 1, at.y >> 1}
	if d.halfChroma {
		// Some encoders calculate this vector in a different way.
		x, y := v.x>>1|v.x&1, v.y>>1
		at, half = point{8*d.x + x>>1, 4*d.y + y>>1}, x&1+y&1<<1
	}
	d.moveFieldChroma(m, at, half, isOutside)
}

// moveFieldChroma predicts the chroma in one field of a macroblock.
//
// Parameters:
//   - m: the fields.
//   - at: the position in the field in full pixels.
//   - half: refer to [decoder.moveBlock].
//   - isOutside: a part of the luma is outside of the reference.
func (d *decoder) moveFieldChroma(m *fieldMove, at point, half int, isOutside bool) {
	d.limitChroma(m.reference, isOutside)
	for i := 1; i < 3; i++ {
		src, stride := m.block(d.spare, i, at, 8+half&1, 4+half>>1)
		if d.edgeBug && isOutside && i == 1 && m.source == 1 && half>>1 != 0 {
			src = d.breakLastRow(m, at)
		}
		blocks.HalfPels[m.mode][blocks.Size8][half].Best(d.pixels(i, 0, m.target), src, stride, 4)
	}
}

// breakLastRow returns a block of the first chroma plane with the error of old versions of FFmpeg. They wrote the first row of the
// block in the other plane to the last row of this one.
//
// Parameters:
//   - m: the fields. The reference of the block is the lower field.
//   - at: refer to [decoder.moveFieldChroma].
func (d *decoder) breakLastRow(m *fieldMove, at point) []byte {
	const width, height = 9, 10
	p := &m.reference.planes[1]
	src, stride := p.Block(at.x, 2*at.y, width, height, d.spare, p.Stride)
	if &src[0] != &d.spare[0] {
		blocks.CopyBlock(d.spare, src, stride, stride, width, height)
	}
	other, _ := m.reference.planes[2].Block(at.x, 2*at.y, width, 1, d.spare[height*stride:], stride)
	copy(d.spare[(height-1)*stride:][:width], other)
	return d.spare[stride:]
}

// moveOverlapped predicts a macroblock with its vectors and the vectors of the blocks near it.
//
// Parameters: refer to [decoder.moveBlock].
func (d *decoder) moveOverlapped(reference *shown, mode blocks.Mode) {
	p := d.current
	read := func(n, offset int) point { return p.vectors[0][d.at[n]+offset].point() }
	// near has the vectors of the four blocks in the middle, and the vectors around them. A macroblock at the edge of the picture
	// or near an intra macroblock uses its own vectors.
	var near [4][4]point
	for n := range 4 {
		x, y := n&1, n>>1
		own := read(n, 0)
		near[1+y][1+x] = own
		if y == 0 {
			if near[0][1+x] = own; d.y > 0 && !p.kinds[d.mb-d.mbWidth].has(kindIntra) {
				near[0][1+x] = read(n, -d.blockStride)
			}
		} else {
			near[3][1+x] = own // The macroblock below does not have a vector in the bitstream at this time.
		}
		if x == 0 {
			if near[1+y][0] = own; d.x > 0 && !p.kinds[d.mb-1].has(kindIntra) {
				near[1+y][0] = read(n, -1)
			}
		} else if near[1+y][3] = own; d.x+1 < d.mbWidth && !p.kinds[d.mb+1].has(kindIntra) {
			near[1+y][3] = read(n, 1)
		}
	}
	var sum point
	stride := p.planes[0].Stride
	for n := range 4 {
		x, y := 1+n&1, 1+n>>1
		vectors := [blocks.OverlapCount]point{
			blocks.OverlapMiddle: near[y][x], blocks.OverlapTop: near[y-1][x], blocks.OverlapLeft: near[y][x-1],
			blocks.OverlapRight: near[y][x+1], blocks.OverlapBottom: near[y+1][x],
		}
		var overlap blocks.Overlap
		for i, v := range vectors {
			source := d.overlap[0] // The prediction with the vector in the middle.
			if i == 0 || v != vectors[blocks.OverlapMiddle] {
				source = d.overlap[min(i, 1)]
				d.moveLuma8(reference, mode, n, v, source)
			}
			overlap.Add(i, source, stride)
		}
		overlap.Write(d.pixels(0, 8*(n&1), 8*(n>>1)), stride)
		sum = sum.add(vectors[blocks.OverlapMiddle])
	}
	d.moveChroma(reference, mode, sum)
}

// storeVector stores the vectors of the current macroblock for the prediction of the next ones. The decoder has already stored
// them if there are four.
func (d *decoder) storeVector() {
	if d.parts == kindFour {
		return
	}
	v := d.vectors[0][0]
	switch {
	case d.intra:
		v = point{}
	case d.parts == kindField:
		w := d.vectors[0][1]
		v = point{v.x + w.x, v.y + w.y}
		v.x = v.x>>1 | v.x&1
		d.fieldVectors[d.mb] = [2]vector{d.vectors[0][0].vector(), w.vector()}
		d.current.fields[d.mb] = [2]uint8{uint8(d.fields[0][0]), uint8(d.fields[0][1])}
	}
	d.setVectors(0, v)
}

// setVectors stores the same vector for the four blocks of the current macroblock.
//
// Parameters:
//   - direction: 0 for forward, and 1 for backward.
//   - v: the vector.
func (d *decoder) setVectors(direction int, v point) {
	table, stored := d.current.vectors[direction], v.vector()
	for _, at := range d.at[:4] {
		table[at] = stored
	}
}

// median returns the median of three numbers.
//
// Parameters:
//   - a, b, c: the numbers.
func median(a, b, c int16) int { return int(max(min(a, b), min(max(a, b), c))) }

// medianVector returns the median of the parts of three vectors.
//
// Parameters:
//   - a, b, c: the vectors.
func medianVector(a, b, c vector) point { return point{median(a.x, b.x, c.x), median(a.y, b.y, c.y)} }

// predictVector returns the prediction for a vector from the blocks to the left, above, and above to the right.
//
// Parameters:
//   - n: the number of the block.
//   - direction: 0 for forward, and 1 for backward.
func (d *decoder) predictVector(n, direction int) point {
	table, at := d.current.vectors[direction], d.at[n]
	left := &table[at-1]
	right := at - d.blockStride + [4]int{2, 1, 1, -1}[n] // The block above to the right.
	if !d.isFirstLine || n == 3 {
		return medianVector(*left, table[at-d.blockStride], table[right])
	}
	// The blocks above are not in the same slice.
	endsAbove := d.x+1 == d.startX && d.followsMPEG4
	switch {
	case n == 2:
		if d.x == d.startX {
			*left = vector{}
		}
		return medianVector(*left, table[at-d.blockStride], table[right])
	case n == 0 && d.x == d.startX:
		return point{}
	case n == 0 && endsAbove && d.x == 0:
		return table[right].point()
	case endsAbove:
		return medianVector(*left, vector{}, table[right])
	}
	return left.point()
}
