// Motion compensation and reconstruction of macroblocks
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

// Ported to Go from libavcodec/mpegvideo_motion.c, libavcodec/mpeg4video.c, and libavcodec/mpegvideo_enc.c in FFmpeg 9.1.

package mpegenc

import (
	"github.com/avsuite-go/ffmpeg/avcodec/blocks"
)

import "github.com/avsuite-go/ffmpeg/avutil"

// vectorType tells how many vectors a macroblock has.
type vectorType uint8

// These are the values of [vectorType].
const (
	motion16x16  vectorType = iota // One vector.
	motion8x8                      // A vector for each block.
	motionFields                   // A vector for each field.
)

// directions is a set of reference pictures.
type directions uint8

// These are the bits of [directions].
const (
	moveForward  directions = 1 << iota // From the previous picture.
	moveBackward                        // From the next picture.
	moveDirect                          // The vectors depend on the next picture. The other two bits are also set.
	moveBoth     = moveForward | moveBackward
)

// fetch returns the pixels from a position of a reference picture. If a part of the block is outside the borders of the
// plane, the function copies the block and repeats the pixels at the edges.
//
// Parameters:
//   - p: the plane.
//   - x, y: the position. It can be outside the picture.
//   - width, height: the size of the block.
func (s *slice) fetch(p *plane, x, y, width, height int) []byte {
	if x >= -planeBorder && y >= -planeBorder && x+width <= p.width+planeBorder && y+height <= p.height+planeBorder {
		return p.at(x, y)
	}
	if need := height * p.stride; len(s.border) < need {
		s.border = make([]byte, need)
	}
	for row := range height {
		src := p.at(0, min(max(y+row, 0), p.height-1))
		dst := s.border[row*p.stride:][:width]
		for column := range dst {
			dst[column] = src[min(max(x+column, 0), p.width-1)]
		}
	}
	return s.border
}

// fieldMove has the values that are different when a vector moves only one field.
type fieldMove struct {
	shift          uint // 1 for fields, and 0 for frames.
	target, source int  // The field to write, and the field to read.
}

// compensate predicts a macroblock from one reference picture.
//
// Parameters:
//   - direction: 0 for the previous picture and 1 for the next picture.
//   - reference: the planes of the reference picture.
//   - mode: refer to [blocks.Mode].
func (s *slice) compensate(direction int, reference *[3]plane, mode blocks.Mode) {
	vectors := &s.mv[direction]
	switch s.vectorType {
	case motion16x16:
		s.compensateBlock(reference, mode, vectors[0], fieldMove{})
	case motionFields:
		for i := range 2 {
			s.compensateBlock(reference, mode, vectors[i], fieldMove{shift: 1, target: i, source: s.fieldSelect[direction][i]})
		}
	case motion8x8:
		s.compensateParts(reference, mode, vectors)
	}
}

// compensateBlock predicts all planes of a macroblock, or of one of its fields, with one vector.
//
// Parameters:
//   - reference, mode: refer to [slice.compensate].
//   - v: the vector.
//   - field: the fields to use.
func (s *slice) compensateBlock(reference *[3]plane, mode blocks.Mode, v point, field fieldMove) {
	height := 16 >> field.shift
	mask := 1<<s.vectorShift - 1
	x, y := 16*s.mbX+v.x>>s.vectorShift, s.mbY*height+v.y>>s.vectorShift
	stride := s.stride << field.shift
	src := s.fetch(&reference[0], x, y<<field.shift, 17, 17+int(field.shift))[field.source*s.stride:]
	dst := s.output.pixels(0, field.target*s.stride)
	part := point{v.x & mask, v.y & mask}
	switch {
	case !s.quarter:
		blocks.HalfPels[mode][blocks.Size16][part.x+2*part.y].Best(dst, src, stride, height)
	case field.shift == 0:
		s.quarterFilter.Move(mode, dst, src, stride, 16, part.x+4*part.y)
	default:
		s.quarterFilter.Move(mode, dst, src, stride, 8, part.x+4*part.y)
		s.quarterFilter.Move(mode, dst[8:], src[8:], stride, 8, part.x+4*part.y)
	}
	if s.options.gray {
		return
	}

	chroma := s.chromaVector(v, field.shift != 0)
	chromaHeight := height >> s.chromaShift
	stride = s.chromaStride << field.shift
	for i := 1; i < 3; i++ {
		src := s.fetch(&reference[i], 8*s.mbX+chroma.x>>1, (s.mbY*chromaHeight+chroma.y>>1)<<field.shift, 9, (chromaHeight+1)<<field.shift)
		blocks.HalfPels[mode][blocks.Size8][chroma.x&1+chroma.y&1*2].Best(
			s.output.pixels(i, field.target*s.chromaStride), src[field.source*s.chromaStride:], stride, chromaHeight)
	}
}

// chromaVector converts a vector of a macroblock to half pixels of the chroma.
//
// Parameters:
//   - v: the vector.
//   - isField: true if the vector moves a field.
func (s *slice) chromaVector(v point, isField bool) point {
	round := func(v int) int { return v>>1 | v&1 }
	switch {
	case s.family == familyH263 && s.quarter && isField:
		return point{round(v.x / 2), round(v.y >> 1)}
	case s.family == familyH263 && s.quarter:
		return point{round(v.x / 2), round(v.y / 2)}
	case s.family == familyH263:
		return point{round(v.x), round(v.y)}
	case s.family == familyH261:
		return v.scaleDown(4).scale(2) // The chroma moves only by full pixels.
	case s.chromaShift == 0:
		return point{v.x / 2, v.y}
	}
	return v.halve()
}

// compensateParts predicts all planes of a macroblock with four vectors.
//
// Parameters:
//   - reference, mode: refer to [slice.compensate].
//   - vectors: the vectors.
func (s *slice) compensateParts(reference *[3]plane, mode blocks.Mode, vectors *[4]point) {
	mask := 1<<s.vectorShift - 1
	sum := point{}
	for i, v := range vectors {
		at := point{16*s.mbX + 8*(i&1), 16*s.mbY + 8*(i>>1)}
		at, part := s.limitPosition(at.add(v.shift(s.vectorShift)), point{v.x & mask, v.y & mask}, 16)
		src := s.fetch(&reference[0], at.x, at.y, 9, 9)
		dst := s.output.pixels(0, 8*(i&1)+8*(i>>1)*s.stride)
		if s.quarter {
			s.quarterFilter.Move(mode, dst, src, s.stride, 8, part.x+4*part.y)
			sum = sum.add(v.halve())
		} else {
			blocks.HalfPels[mode][blocks.Size8][part.x+2*part.y].Best(dst, src, s.stride, 8)
			sum = sum.add(v)
		}
	}
	s.compensateChroma(reference, mode, sum)
}

// compensateChroma predicts the chroma of a macroblock with four vectors.
//
// Parameters:
//   - reference, mode: refer to [slice.compensate].
//   - sum: the sum of the vectors.
func (s *slice) compensateChroma(reference *[3]plane, mode blocks.Mode, sum point) {
	if s.options.gray {
		return
	}
	chroma := point{roundChroma(sum.x), roundChroma(sum.y)}
	at, part := s.limitPosition(point{8 * s.mbX, 8 * s.mbY}.add(chroma.shift(1)), point{chroma.x & 1, chroma.y & 1}, 8)
	for i := 1; i < 3; i++ {
		src := s.fetch(&reference[i], at.x, at.y, 9, 9)
		blocks.HalfPels[mode][blocks.Size8][part.x+2*part.y].Best(s.output.pixels(i, 0), src, s.chromaStride, 8)
	}
}

// limitPosition limits the position of a block to the area near the picture.
//
// Parameters:
//   - at: the position in full pixels.
//   - part: the fraction of the position.
//   - size: the size of a macroblock in this plane.
func (s *slice) limitPosition(at, part point, size int) (point, point) {
	end := point{s.width * size / 16, s.height * size / 16}
	at = at.clip(point{-size, -size}, end)
	if at.x == end.x {
		part.x = 0
	}
	if at.y == end.y {
		part.y = 0
	}
	return at, part
}

// predict calculates the prediction of the current macroblock from one or two reference pictures.
func (s *slice) predict() {
	mode := blocks.Put
	if s.noRounding && s.kind != avutil.PictureB {
		mode = blocks.PutNoRound
	}
	if s.overlapsMotion {
		s.overlapBlocks(mode)
		return
	}
	if s.directions&moveForward != 0 {
		s.compensate(0, &s.previous.planes, mode)
		mode = blocks.Average
	}
	if s.directions&moveBackward != 0 {
		s.compensate(1, &s.next.planes, mode)
	}
	if s.changePrediction != nil {
		s.changePrediction(s)
	}
}

// setDirectVectors calculates the vectors of the direct mode from the macroblock at the same position in the next picture.
//
// Parameters:
//   - v: the correction.
func (s *slice) setDirectVectors(v point) {
	s.vectorType = motion16x16
	if s.next.types[s.xy] == motion8x8 || s.quarter {
		s.vectorType = motion8x8
	}
	// The four blocks have the same vector if the other macroblock has only one.
	for i, block := range s.blocks[:4] {
		s.setDirectVector(i, v, s.next.vectors[block].point())
	}
}

// setDirectVector calculates one pair of vectors for the direct mode.
//
// Parameters:
//   - i: the number of the block.
//   - v: the correction.
//   - located: the vector of the next picture.
func (s *slice) setDirectVector(i int, v, located point) {
	past, distance := s.pastDistance, s.referenceDistance
	pair := func(v, located int) (forward, backward int) {
		forward = located*past/distance + v
		if v != 0 {
			return forward, forward - located
		}
		return forward, located * (past - distance) / distance
	}
	s.mv[0][i].x, s.mv[1][i].x = pair(v.x, located.x)
	s.mv[0][i].y, s.mv[1][i].y = pair(v.y, located.y)
}

// blockPlace is the position of a block in a macroblock.
type blockPlace struct{ plane, offset, stride int }

// setPlaces calculates the position of each block.
//
// Parameters:
//   - interlaced: true if each block has the rows of one field.
func (s *slice) setPlaces(interlaced bool) {
	step := func(stride, height int, interlaced bool) (offset, rowStride int) {
		if interlaced {
			return stride, 2 * stride
		}
		return height * stride, stride
	}
	offset, stride := step(s.stride, 8, interlaced)
	for i := range 4 {
		s.places[i] = blockPlace{offset: 8*(i&1) + offset*(i>>1), stride: stride}
	}
	offset, stride = step(s.chromaStride, 8, interlaced && s.chromaShift == 0)
	for i := 4; i < s.blockCount; i++ {
		part := (i - 4) >> 1 // The number of the block in its plane.
		s.places[i] = blockPlace{plane: 1 + i&1, offset: offset * part, stride: stride}
		if s.chromaColumnShift == 0 {
			s.places[i].offset = offset*(part>>1) + 8*(part&1)
		}
	}
}

// reconstruct adds the coefficients to the prediction. The result is the picture that the decoder shows.
func (s *slice) reconstruct() {
	if !s.keepsPicture {
		return
	}
	s.setPlaces(s.interlaced)
	count := s.blockCount
	if s.options.gray {
		count = 4
	}
	for i := range count {
		place, qscale := &s.places[i], s.qscale
		if i > 3 {
			qscale = s.chromaQscale
		}
		dst, b := s.output.pixels(place.plane, place.offset), &s.coefficients[i]
		if s.intra {
			s.unquantize.intra(s, b, i, qscale)
			s.inverse.Best(b)
			blocks.Write.Best(dst, place.stride, b)
		} else if s.lastIndex[i] >= 0 {
			s.unquantize.inter(s, b, i, qscale)
			s.inverse.Best(b)
			blocks.Add.Best(dst, place.stride, b)
		}
	}
}
