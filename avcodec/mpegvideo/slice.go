// Macroblocks of MPEG-1 and MPEG-2 video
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

// Ported to Go from libavcodec/mpeg12dec.c and libavcodec/mpegvideo_dec.c in FFmpeg 9.1.

package mpegvideo

import (
	"errors"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/blocks"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// scene has the data that is the same for all slices of a picture.
type scene struct {
	sequence       *sequence
	coding         *coding
	layout         *layout
	picture        *picture
	references     [2]*picture // The pictures for the predictions in the two directions.
	isSecondField  bool
	skipsTransform bool             // The user does not need the details of the picture.
	swapsChroma    bool             // The order of the chroma planes in the stream is not the usual one.
	startsAtZero   bool             // The slices in the first row have no position.
	types          []macroblockType // The function sets the type and the state of each macroblock. Refer to [decoder].
	skipped        []bool
}

// slice decodes slices. The decoder has one for each thread.
type slice struct {
	scene
	blockReader
	motion

	x, y         int // The position of the macroblock in the frame.
	first        int // The number of the first macroblock of the slice. It is negative if the header is not correct.
	limit        int // The slice must not have macroblocks in this row and in the subsequent rows.
	previousType macroblockType
	usesFields   bool // The transform applies to the rows of one field.

	blocks    [12]blocks.Block
	pattern   uint    // The blocks with coefficients. Bit 0 is for the first block.
	positions [12]int // The position of the last coefficient in these blocks.
}

// errCrossing shows that a slice has macroblocks in the rows of a different thread.
var errCrossing = errors.New("mpegvideo: the slice has too many macroblocks")

// prepare prepares for the slices of a different picture.
//
// Parameters:
//   - scene: the data of the picture.
func (s *slice) prepare(scene scene) {
	c := scene.coding
	s.scene, s.limit = scene, scene.layout.rows
	s.isMPEG2, s.precision = c.isMPEG2, c.precision
	s.order, s.intraBook = &ZigzagOrder, coefficientBooks[0]
	if c.alternateOrder {
		s.order = &AlternateOrder
	}
	if c.usesIntraBook {
		s.intraBook = coefficientBooks[1]
	}
}

// number returns the number of the current macroblock in the picture.
func (s *slice) number() int { return s.y*s.layout.columns + s.x }

// isFrame tells if the picture is a frame. If not, it is one field.
func (s *slice) isFrame() bool { return s.coding.structure == avcodec.StructureFrame }

// readScale reads the scale of the quantizer.
func (s *slice) readScale() {
	code := s.Bits(5)
	if s.scale = int32(2 * code); s.coding.usesNonLinearScales {
		s.scale = int32(NonLinearScales[code])
	}
}

// start prepares for a slice and reads its header.
//
// Parameters:
//   - data: the slice and the rest of the packet.
//   - y: the row of the first macroblock.
func (s *slice) start(data []byte, y int) error {
	s.Reader = bitio.NewReader(data)
	s.first, s.x, s.y = -1, 0, y
	if s.isMPEG2 && s.layout.rows > mostRows {
		s.Skip(3)
	}
	s.usesFields = false
	if s.readScale(); s.scale == 0 {
		return invalid("scale of a slice")
	}
	for s.Flag() { // Ignore additional information.
		s.Skip(8)
		if s.Left() <= 0 {
			return invalid("header of a slice")
		}
	}
	if s.startsAtZero && y == 0 {
		s.Skip(1)
	} else if err := s.readPosition(); err != nil {
		return err
	}
	s.first = s.number()
	s.resetMeans()
	s.last = [2][2][2]int{}
	return nil
}

// readPosition reads the column of the first macroblock.
func (s *slice) readPosition() error {
	for s.Left() > 0 {
		step := int(s.VLC(skipBook))
		if step < 0 {
			return invalid("position of a slice")
		}
		if step < skipMore {
			s.x += step
			break
		}
		if step == skipMore {
			s.x += skipMore
		}
	}
	if s.x >= s.layout.columns {
		return invalid("position of a slice")
	}
	return nil
}

// decode decodes a slice after its header. If there is an error, the current position is that of the damaged macroblock.
func (s *slice) decode() error {
	rowStep := 2
	if s.isFrame() {
		rowStep = 1
	}
	for skips := 0; ; {
		if s.y >= s.limit {
			return errCrossing
		}
		isSkipped := skips > 0
		var err error
		if isSkipped {
			err = s.skipMacroblock()
			skips--
		} else {
			err = s.readMacroblock()
		}
		if err != nil {
			return err
		}
		s.reconstruct()

		if s.x++; s.x >= s.layout.columns {
			s.x = 0
			if s.y += rowStep; s.y >= s.layout.rows {
				return s.checkEnd()
			}
			if !isSkipped && s.isRestMissing() {
				return s.checkLength()
			}
		}
		if isSkipped {
			continue
		}
		if skips, err = s.readSkips(); err != nil {
			return err
		}
		if skips < 0 {
			return s.checkLength()
		}
		if skips > 0 {
			if s.coding.kind == avutil.PictureI {
				return invalid("macroblock without data in an I picture")
			}
			s.startSkips()
		}
	}
}

// checkLength returns an error if the slice has more bits than the packet.
func (s *slice) checkLength() error {
	if s.Left() < 0 {
		return invalid("length of a slice")
	}
	return nil
}

// checkEnd examines the data after the last macroblock of a picture.
func (s *slice) checkEnd() error {
	const (
		mxfKey       = 0x060E2B
		alphaCode    = 0x201 // The start of an alpha plane of SMPTE 302M streams.
		startZeros   = 23    // A start code has this number of zeros.
		studioLevel  = 5
		studioDetail = 2
	)
	c, left := s.coding, s.Left()
	// The pictures of the format D-10 have a constant size. Any data can follow the last macroblock.
	hasStuffing := s.sequence.chroma == 2 && c.kind == avutil.PictureI && s.sequence.profile == 0 && s.sequence.level == studioLevel &&
		c.precision == studioDetail && c.usesNonLinearScales && !c.alternateOrder && !c.progressive
	if left >= 32 && !hasStuffing {
		next := s.Reader
		next.Align()
		hasStuffing = next.Peek(24) == mxfKey
		if left > 32 && next.Peek(32) == alphaCode {
			return nil
		}
	}
	if left > 0 && !hasStuffing && s.Peek(min(left, startZeros)) != 0 {
		return invalid("end of a slice")
	}
	return s.checkLength()
}

// isRestMissing tells if the stream does not have the last row of the picture. Some streams do not have it if a device does
// not show the row.
func (s *slice) isRestMissing() bool {
	const most = 25
	left := s.Left()
	return s.y >= (s.layout.height+blockSize-1)/blockSize && !s.sequence.progressive && left >= 0 && left <= most && s.Peek(left) == 0
}

// readSkips reads the number of macroblocks without data before the next macroblock. It is negative at the end of the slice.
func (s *slice) readSkips() (skips int, err error) {
	for {
		switch code := int(s.VLC(skipBook)); code {
		case -1:
			return 0, invalid("number of macroblocks without data")
		case skipMore:
			skips += skipMore
		case stuffing:
		case sliceEnd:
			if skips != 0 || s.Peek(15) != 0 {
				return 0, invalid("end of a slice")
			}
			return -1, nil
		default:
			return skips + code, nil
		}
	}
}

// startSkips sets the vectors for macroblocks without data.
func (s *slice) startSkips() {
	s.resetMeans()
	s.pattern = 0
	s.kind = motionWhole
	if !s.isFrame() {
		s.kind = motionField
	}
	isBottom := s.coding.structure == avcodec.StructureBottomField
	s.bottom[0][0], s.bottom[1][0] = isBottom, isBottom
	if s.coding.kind == avutil.PictureP {
		s.directions = typeForward
		s.vectors[0][0], s.last[0] = [2]int{}, [2][2]int{}
		return
	}
	s.vectors[0][0], s.vectors[1][0] = s.last[0][0], s.last[1][0]
}

// skipMacroblock prepares a macroblock without data.
func (s *slice) skipMacroblock() error {
	if s.coding.kind == avutil.PictureP {
		s.previousType = typeForward
	} else if s.previousType&typeIntra != 0 {
		return invalid("macroblock without data after an intra macroblock")
	}
	s.types[s.number()], s.skipped[s.number()] = s.previousType, true
	return nil
}

// readType reads the type of a macroblock.
func (s *slice) readType() (macroblockType, error) {
	code := int32(-1)
	switch s.coding.kind {
	case avutil.PictureP:
		code = s.VLC(forwardTypeBook)
	case avutil.PictureB:
		code = s.VLC(bidirectionalTypeBook)
	default:
		if s.Flag() {
			return typeIntra, nil
		}
		if s.Flag() {
			return typeIntra | typeQuantizer, nil
		}
	}
	if code < 0 {
		return 0, invalid("type of a macroblock")
	}
	return macroblockType(code), nil
}

// readMacroblock reads a macroblock.
func (s *slice) readMacroblock() error {
	kind, err := s.readType()
	if err != nil {
		return err
	}
	if kind&typeIntra != 0 {
		err = s.readIntraMacroblock(kind)
	} else {
		err = s.readOtherMacroblock(kind)
	}
	if err != nil {
		return err
	}
	s.previousType = kind
	s.types[s.number()], s.skipped[s.number()] = kind, s.coding.kind == avutil.PictureB
	return nil
}

// blockCount returns the number of blocks in a macroblock.
func (s *slice) blockCount() int { return 4 + 8>>(s.layout.shiftX+s.layout.shiftY) }

// weightsFor selects the weights for a block.
//
// Parameters:
//   - weights: the weights for luma and for chroma.
//   - i: the number of the block.
func (s *slice) weightsFor(weights *[2][64]uint16, i int) *[64]uint16 {
	if i >= 4 && s.isMPEG2 {
		return &weights[1]
	}
	return &weights[0]
}

// readIntraMacroblock reads a macroblock that uses no other picture.
//
// Parameters:
//   - kind: the type.
func (s *slice) readIntraMacroblock(kind macroblockType) error {
	if s.isFrame() && !s.coding.frameOnly {
		s.usesFields = s.Flag()
	}
	if kind&typeQuantizer != 0 {
		s.readScale()
	}
	if s.coding.concealmentVectors {
		if !s.isFrame() {
			s.Skip(1)
		}
		last := &s.last[0]
		for i := range last[0] {
			v := s.readVector(s.coding.ranges[0][i], last[0][i])
			last[0][i], last[1][i] = v, v
		}
		s.Skip(1)
	} else {
		s.last = [2][2][2]int{}
	}
	for i := range s.blockCount() {
		component := 0
		if i >= 4 {
			component = i&1 + 1
		}
		if !s.readIntra(&s.blocks[i], component, s.weightsFor(&s.coding.intraWeights, i)) {
			return invalid("coefficients")
		}
	}
	return nil
}

// readOtherMacroblock reads a macroblock that uses other pictures.
//
// Parameters:
//   - kind: the type.
func (s *slice) readOtherMacroblock(kind macroblockType) error {
	if err := s.readMotion(kind); err != nil {
		return err
	}
	s.resetMeans()
	s.pattern = 0
	if kind&typePattern == 0 {
		return nil
	}
	count := s.blockCount()
	pattern := int(s.VLC(patternBook))
	if more := count - 6; more > 0 && pattern >= 0 {
		pattern = pattern<<more | int(s.Bits(more))
	}
	if pattern <= 0 {
		return invalid("pattern of a macroblock")
	}
	for i := range count {
		if pattern>>(count-1-i)&1 == 0 {
			continue
		}
		last, ok := s.readDifference(&s.blocks[i], s.weightsFor(&s.coding.otherWeights, i))
		if !ok {
			return invalid("coefficients")
		}
		s.positions[i] = last
		s.pattern |= 1 << i
	}
	return nil
}

// readMotion reads the elements between the type and the pattern of a macroblock.
//
// Parameters:
//   - kind: the type.
func (s *slice) readMotion(kind macroblockType) error {
	const codeField, codeWhole, codeDual = 1, 2, 3
	code := uint32(codeWhole)
	usesFrame := s.isFrame()
	if kind&typeZero == 0 && !(usesFrame && s.coding.frameOnly) {
		code = s.Bits(2)
	}
	if usesFrame && !s.coding.frameOnly && kind&typePattern != 0 {
		s.usesFields = s.Flag()
	}
	if kind&typeQuantizer != 0 {
		s.readScale()
	}
	s.directions = kind & (typeForward | typeBackward)
	if kind&typeZero != 0 {
		if s.kind = motionWhole; !usesFrame {
			s.kind = motionField
			s.bottom[0][0] = s.coding.structure == avcodec.StructureBottomField
		}
		s.vectors[0][0], s.last[0] = [2]int{}, [2][2]int{}
		return nil
	}

	var read func(direction int)
	switch {
	case code == codeWhole && usesFrame:
		s.kind, read = motionWhole, s.readWholeVector
	case code == codeWhole:
		s.kind, read = motion16x8, s.readFieldVectors
	case code == codeField:
		s.kind, read = motionField, s.readFieldVectors
	case code == codeDual && !s.sequence.progressive:
		s.kind, read = motionDual, s.readDualVectors
	default:
		return invalid("type of the motion")
	}
	for direction, bit := range [2]macroblockType{typeForward, typeBackward} {
		if kind&bit != 0 {
			read(direction)
		}
	}
	return nil
}

// reconstruct makes the pixels of the macroblock.
func (s *slice) reconstruct() {
	if s.previousType&typeIntra != 0 {
		for i := range s.blockCount() {
			dst, stride := s.locate(i)
			blocks.Inverse.Best(&s.blocks[i])
			blocks.Write.Best(dst, stride, &s.blocks[i])
		}
		return
	}
	s.predict()
	if s.skipsTransform {
		return
	}
	for pattern := s.pattern; pattern != 0; pattern &= pattern - 1 {
		i := bits.TrailingZeros(pattern)
		b := &s.blocks[i]
		dst, stride := s.locate(i)
		if s.positions[i] == 0 && b[lastCoefficient] == 0 {
			blocks.AddMean.Best(dst, stride, b[0])
			continue
		}
		blocks.Inverse.Best(b)
		blocks.Add.Best(dst, stride, b)
	}
}

// locate returns the pixels from the first pixel of a block, and the distance between two rows of the block.
//
// Parameters:
//   - i: the number of the block in the macroblock.
func (s *slice) locate(i int) (dst []byte, stride int) {
	plane, isRight, isLow, usesFields := 0, i&1 != 0, i&2 != 0, s.usesFields
	if i >= 4 {
		plane, isRight = i&1+1, i >= 8
		if s.swapsChroma {
			plane = 3 - plane
		}
		usesFields = usesFields && s.layout.shiftY == 0
	}
	shiftX, shiftY := s.layout.planeShifts(plane)
	stride = s.picture.strides[plane]
	at := blockSize * s.x >> shiftX
	if isRight {
		at += 8
	}
	if s.isFrame() {
		at += blockSize * s.y >> shiftY * stride
	} else {
		at += s.y & 1 * stride
		stride *= 2
		at += blockSize * (s.y >> 1) >> shiftY * stride
	}
	next := 8 * stride // The distance to the lower blocks.
	if usesFields {
		next = stride
		stride *= 2
	}
	if isLow {
		at += next
	}
	return s.picture.planes[plane][at:], stride
}
