// Motion in MPEG-1 and MPEG-2 video
// Copyright (c) 2000, 2001 Fabrice Bellard
// Copyright (c) 2002-2013 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libavcodec/mpeg12dec.c and libavcodec/mpegvideo_motion.c in FFmpeg 9.1.

package mpegvideo

import (
	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/blocks"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// motionType tells how the vectors of a macroblock apply.
type motionType uint8

const (
	motionWhole motionType = iota // One vector for the macroblock.
	motionField                   // In a frame, one vector for each field. In a field, one vector for the macroblock.
	motion16x8                    // In a field, one vector for each half of the macroblock.
	motionDual                    // One vector for fields with the same parity, and vectors near it for the opposite parity.
)

// invalidVector is the component of a vector that is not correct. It points out of the picture.
const invalidVector = 0xFFFF

// motion has the vectors of a macroblock.
type motion struct {
	kind       motionType
	directions macroblockType // The bits typeForward and typeBackward.
	vectors    [2][4][2]int   // The indexes are the direction, the number of the vector, and the component. The unit is half a pixel.
	bottom     [2][2]bool     // For each direction and vector, the vector refers to the bottom field.
	last       [2][2][2]int   // The last vectors in the stream, for the next difference. The unit of a frame applies.
}

// readVector reads one component of a vector.
//
// Parameters:
//   - limit: the code of the largest vector.
//   - last: the same component of the last vector.
func (s *slice) readVector(limit, last int) int {
	code := int(s.VLC(vectorBook))
	switch code {
	case 0:
		return last
	case -1:
		return invalidVector
	}
	negative, size := s.Flag(), limit-1
	if size > 0 {
		code = (code-1)<<size | int(s.Bits(size)) + 1
	}
	if negative {
		code = -code
	}
	// The sum has a limited range, and starts again at the other end.
	unused := 32 - 5 - size
	return int(int32(last+code) << unused >> unused)
}

// readSmallVector reads the small vector of the dual motion.
func (s *slice) readSmallVector() int {
	switch {
	case !s.Flag():
		return 0
	case s.Flag():
		return -1
	}
	return 1
}

// readWholeVector reads the vector for a macroblock in a frame.
//
// Parameters:
//   - direction: 0 for the previous picture and 1 for the next picture.
func (s *slice) readWholeVector(direction int) {
	last := &s.last[direction]
	for i := range last[0] {
		v := s.readVector(s.coding.ranges[direction][i], last[0][i])
		last[0][i], last[1][i] = v, v
		if s.coding.fullPixels[direction] {
			v *= 2
		}
		s.vectors[direction][0][i] = v
	}
}

// readFieldVectors reads vectors that apply to fields.
//
// Parameters:
//   - direction: refer to [slice.readWholeVector].
func (s *slice) readFieldVectors(direction int) {
	last, vectors := &s.last[direction], &s.vectors[direction]
	limits := &s.coding.ranges[direction]
	inFrame := s.coding.structure == avcodec.StructureFrame
	count := 2
	if s.kind == motionField && !inFrame {
		count = 1
	}
	for i := range count {
		s.bottom[direction][i] = s.Flag()
		x := s.readVector(limits[0], last[i][0])
		if !inFrame {
			vectors[i] = [2]int{x, s.readVector(limits[1], last[i][1])}
			last[i] = vectors[i]
			continue
		}
		y := s.readVector(limits[1], last[i][1]>>1)
		vectors[i], last[i] = [2]int{x, y}, [2]int{x, 2 * y}
	}
	if count == 1 {
		last[1] = last[0]
	}
}

// readDualVectors reads the vector and the small vector of the dual motion, and calculates the other vectors. The vectors with
// the indexes 0 and 1 refer to the field with the same parity.
//
// Parameters:
//   - direction: refer to [slice.readWholeVector].
func (s *slice) readDualVectors(direction int) {
	last, vectors := &s.last[direction], &s.vectors[direction]
	shift := 0
	if s.coding.structure == avcodec.StructureFrame {
		shift = 1
	}
	x := s.readVector(s.coding.ranges[direction][0], last[0][0])
	smallX := s.readSmallVector()
	y := s.readVector(s.coding.ranges[direction][1], last[0][1]>>shift)
	smallY := s.readSmallVector()
	last[0] = [2]int{x, y << shift}
	last[1] = last[0]
	vectors[0], vectors[1] = [2]int{x, y}, [2]int{x, y}

	// The time between the fields with different parity is not the same as between the fields with the same parity.
	scaled := func(v, factor int) int {
		if v > 0 {
			return (v*factor + 1) >> 1
		}
		return v * factor >> 1
	}
	opposite := func(factor, shiftY int) [2]int {
		return [2]int{scaled(x, factor) + smallX, scaled(y, factor) + smallY + shiftY}
	}
	switch {
	case s.coding.structure == avcodec.StructureTopField:
		vectors[2] = opposite(1, -1)
	case s.coding.structure == avcodec.StructureBottomField:
		vectors[2] = opposite(1, 1)
	case s.coding.topFieldFirst:
		vectors[2], vectors[3] = opposite(1, -1), opposite(3, 1)
	default:
		vectors[2], vectors[3] = opposite(3, -1), opposite(1, 1)
	}
}

// area is a part of a macroblock that moves with one vector.
type area struct {
	step      int // The distance between two rows of the area in rows of the frame: 1 for a frame and 2 for a field.
	first     int // The first row in the frame: 1 for the bottom field.
	row       int // The luma row in the field or in the frame.
	height    int // The number of luma rows.
	reference *picture
	bottom    bool // Use the bottom field of the reference.
}

// move predicts an area. It sets the pixels to zero if the vector is not correct. FFmpeg does not change them then, thus they are
// from an old picture.
//
// Parameters:
//   - mode: how to write the pixels.
//   - a: the area.
//   - v: the vector.
func (s *slice) move(mode blocks.Mode, a area, v [2]int) {
	l := s.layout
	x, y := blockSize*s.x+v[0]>>1, a.row+v[1]>>1
	isCorrect := x >= 0 && y >= 0 && x < blockSize*l.columns-v[0]&1-blockSize+1 && y < blockSize*l.rows/a.step-v[1]&1-a.height+1
	if !isCorrect && mode == blocks.Average {
		return
	}
	from := 0
	if a.bottom {
		from = 1
	}
	x, row, height, size := blockSize*s.x, a.row, a.height, blocks.Size16
	for plane := range s.picture.planes {
		if plane == 1 {
			// The vector has the unit of the smaller planes. The division drops the fraction.
			if l.shiftX > 0 {
				x, v[0], size = x/2, v[0]/2, blocks.Size8
			}
			if l.shiftY > 0 {
				row, v[1], height = row/2, v[1]/2, height/2
			}
		}
		stride := s.picture.strides[plane]
		dst := s.picture.planes[plane][(a.first+row*a.step)*stride+x:]
		if !isCorrect {
			for i := range height {
				clear(dst[i*a.step*stride:][:blockSize>>size])
			}
			continue
		}
		src := a.reference.planes[plane][(from+(row+v[1]>>1)*a.step)*stride+x+v[0]>>1:]
		blocks.HalfPels[mode][size][v[0]&1|v[1]&1<<1].Best(dst, src, stride*a.step, height)
	}
}

// predict makes the pixels of the macroblock from other pictures.
func (s *slice) predict() {
	mode := blocks.Put
	if s.directions&typeForward != 0 {
		s.predictFrom(mode, 0, s.references[0])
		mode = blocks.Average
	}
	if s.directions&typeBackward != 0 {
		s.predictFrom(mode, 1, s.references[1])
	}
}

// predictFrom makes the prediction for one direction.
//
// Parameters:
//   - mode: how to write the pixels.
//   - direction: refer to [slice.readWholeVector].
//   - reference: the picture for this direction.
func (s *slice) predictFrom(mode blocks.Mode, direction int, reference *picture) {
	vectors, bottom := &s.vectors[direction], &s.bottom[direction]
	if s.coding.structure == avcodec.StructureFrame {
		switch s.kind {
		case motionWhole:
			s.move(mode, area{step: 1, row: blockSize * s.y, height: blockSize, reference: reference}, vectors[0])
			return
		case motionField:
			for field := range 2 {
				s.move(mode, area{2, field, blockSize / 2 * s.y, blockSize / 2, reference, bottom[field]}, vectors[field])
			}
			return
		}
		for i := range 2 {
			for field := range 2 {
				s.move(mode, area{2, field, blockSize / 2 * s.y, blockSize / 2, reference, field^i == 1}, vectors[2*i+field])
			}
			mode = blocks.Average
		}
		return
	}

	isBottom := s.coding.structure == avcodec.StructureBottomField
	a := area{step: 2, first: s.y & 1, row: s.y >> 1 * blockSize, height: blockSize}
	// from selects the field for a vector. The second field of a picture can refer to the first field.
	from := func(isOther bool) {
		a.reference, a.bottom = reference, isOther != isBottom
		if isOther && s.isSecondField && s.coding.kind != avutil.PictureB {
			a.reference = s.picture
		}
	}
	switch s.kind {
	case motion16x8:
		a.height /= 2
		for i := range 2 {
			from(bottom[i] != isBottom)
			s.move(mode, a, vectors[i])
			a.row += a.height
		}
	case motionDual:
		from(false)
		s.move(mode, a, vectors[0])
		from(true)
		s.move(blocks.Average, a, vectors[2])
	default:
		from(bottom[0] != isBottom)
		s.move(mode, a, vectors[0])
	}
}
