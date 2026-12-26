// Headers for the decoder of MPEG-1 and MPEG-2 video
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

// Ported to Go from libavcodec/mpeg12dec.c in FFmpeg 9.1.

package mpegvideo

import (
	"errors"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// These start codes and types of extensions are only important for the decoder. The file parser.go has the other values.
const (
	codeUserData = 0x1B2
	codeGroup    = 0x1B8
	codeNone     = 0x200 // Values from here are not start codes.
)

// invalid makes an error for data that is not correct.
//
// Parameters:
//   - part: the part of the stream.
func invalid(part string) error {
	return errors.Join(errors.New("mpegvideo: invalid "+part), avutil.ErrInvalidData)
}

// coding has the elements in the headers that are important for the macroblocks of a picture.
type coding struct {
	isMPEG2             bool
	kind                avutil.PictureType // It is unknown if there is no correct picture header.
	structure           avcodec.PictureStructure
	fullPixels          [2]bool   // For each direction, the unit of the vectors is one pixel.
	ranges              [2][2]int // The code of the largest vector for each direction and component.
	precision           int       // The number of bits that the mean values have in addition to 8.
	topFieldFirst       bool
	repeatsFirstField   bool
	frameOnly           bool // The macroblocks of a frame do not use fields.
	concealmentVectors  bool // The intra macroblocks have vectors.
	usesNonLinearScales bool
	usesIntraBook       bool // Use a special table for the coefficients of intra blocks.
	alternateOrder      bool
	progressive         bool // The two fields of the picture have the same time.

	// These are the weights of the coefficients. The first index is 0 for luma and 1 for chroma.
	intraWeights, otherWeights [2][64]uint16
}

// resetWeights sets the usual weights.
//
// Parameters:
//   - intra: change the weights for intra blocks. If not, change the weights for other blocks.
func (c *coding) resetWeights(intra bool) {
	if intra {
		c.intraWeights = [2][64]uint16{IntraMatrix, IntraMatrix}
		return
	}
	for plane := range c.otherWeights {
		for i := range c.otherWeights[plane] {
			c.otherWeights[plane][i] = 16
		}
	}
}

// readWeights reads weights. It stops at a weight that is not correct. The function keeps the subsequent weights then.
//
// Parameters:
//   - r: the header.
//   - intra: the weights are for intra blocks.
//   - weights: the destinations.
func readWeights(r *bitio.Reader, intra bool, weights ...*[64]uint16) {
	for i, position := range ZigzagOrder {
		v := uint16(r.Bits(8))
		if v == 0 {
			return
		}
		if intra && i == 0 {
			v = 8 // Some streams have an incorrect value.
		}
		for _, w := range weights {
			w[position] = v
		}
	}
}

// readMatrices reads the extension with new weights.
//
// Parameters:
//   - r: the extension.
func (c *coding) readMatrices(r *bitio.Reader) {
	if r.Flag() {
		readWeights(r, true, &c.intraWeights[0], &c.intraWeights[1])
	}
	if r.Flag() {
		readWeights(r, false, &c.otherWeights[0], &c.otherWeights[1])
	}
	if r.Flag() {
		readWeights(r, true, &c.intraWeights[1])
	}
	if r.Flag() {
		readWeights(r, false, &c.otherWeights[1])
	}
}

// readPicture reads the header of a picture. The type of the picture is unknown if the header is not correct.
//
// Parameters:
//   - r: the header.
func (c *coding) readPicture(r *bitio.Reader) {
	r.Skip(10)
	c.kind = avutil.PictureUnknown
	code := r.Bits(3)
	if code < 1 || code > 3 {
		return
	}
	c.kind = pictureType(code)
	r.Skip(16)
	for direction := range int(code) - 1 {
		c.fullPixels[direction] = r.Flag()
		limit := int(max(r.Bits(3), 1))
		c.ranges[direction] = [2]int{limit, limit}
	}
}

// extendPicture reads the extension of a picture header.
//
// Parameters:
//   - r: the extension.
//   - guess: find the type of the picture if it is not known.
func (c *coding) extendPicture(r *bitio.Reader, guess bool) {
	const unused = 15
	c.fullPixels = [2]bool{}
	for i := range 4 {
		c.ranges[i>>1][i&1] = int(max(r.Bits(4), 1))
	}
	if c.kind == avutil.PictureUnknown && guess {
		switch none := [2]int{unused, unused}; {
		case c.ranges[1] != none:
			c.kind = avutil.PictureB
		case c.ranges[0] != none:
			c.kind = avutil.PictureP
		default:
			c.kind = avutil.PictureI
		}
	}
	c.precision, c.structure = int(r.Bits(2)), avcodec.PictureStructure(r.Bits(2))
	for _, flag := range []*bool{
		&c.topFieldFirst, &c.frameOnly, &c.concealmentVectors, &c.usesNonLinearScales, &c.usesIntraBook, &c.alternateOrder,
		&c.repeatsFirstField,
	} {
		*flag = r.Flag()
	}
	r.Skip(1)
	c.progressive = r.Flag()
}

// extraFields returns the number of additional fields for which a device shows a picture.
//
// Parameters:
//   - progressive: all pictures of the sequence are progressive.
func (c *coding) extraFields(progressive bool) int {
	switch {
	case !c.repeatsFirstField:
		return 0
	case progressive && c.topFieldFirst:
		return 4
	case progressive:
		return 2
	case c.progressive:
		return 1
	}
	return 0
}

// readSequence reads the header of a sequence.
//
// Parameters:
//   - r: the header.
func (d *decoder) readSequence(r *bitio.Reader) error {
	s, c := d.sequence, &d.coding
	marker := *r
	marker.Skip(12 + 12 + 4 + 4 + 18)
	s.read(r)
	s.lowDelay = d.sequence.lowDelay || d.settings.lowDelay
	if FrameRates[s.rate].Num == 0 {
		s.rate = 1
	}
	if marker.Bit() == 0 {
		d.sequence.aspect, d.sequence.rate, d.sequence.bitRate = s.aspect, s.rate, s.bitRate
		return invalid("header of a sequence")
	}
	r.Skip(1)
	if c.resetWeights(true); r.Flag() {
		readWeights(r, true, &c.intraWeights[0], &c.intraWeights[1])
	}
	if c.resetWeights(false); r.Flag() {
		readWeights(r, false, &c.otherWeights[0], &c.otherWeights[1])
	}
	if r.Peek(23) != 0 { // The next start code must follow.
		d.sequence.aspect, d.sequence.rate, d.sequence.bitRate = s.aspect, s.rate, s.bitRate
		return invalid("header of a sequence")
	}
	d.sequence = s
	d.isFirstField = false
	c.isMPEG2, c.progressive, c.frameOnly, c.structure = false, true, true, avcodec.StructureFrame
	return nil
}

// extendSequence reads the extension of a sequence header.
//
// Parameters:
//   - r: the extension.
func (d *decoder) extendSequence(r *bitio.Reader) {
	s := &d.sequence
	width, height := s.width, s.height
	s.extend(r)
	s.width, s.height = s.width|width, s.height|height
	s.chroma = max(s.chroma, 1)
	s.lowDelay = s.lowDelay || d.settings.lowDelay
	d.coding.isMPEG2 = true
}

// readPan reads the extension that tells which part of the picture a device must show.
//
// Parameters:
//   - r: the extension.
func (d *decoder) readPan(r *bitio.Reader) {
	c, count := &d.coding, 1
	switch {
	case d.sequence.progressive && c.repeatsFirstField:
		if count++; c.topFieldFirst {
			count++
		}
	case !d.sequence.progressive && c.structure == avcodec.StructureFrame:
		if count++; c.repeatsFirstField {
			count++
		}
	}
	for i := range count {
		for j := range d.pan.Positions[i] {
			d.pan.Positions[i][j] = int16(r.Signed(16))
			r.Skip(1)
		}
	}
}

// readExtension reads an extension.
//
// Parameters:
//   - data: the data after the start code.
func (d *decoder) readExtension(data []byte) {
	r := bitio.NewReader(data)
	switch r.Bits(4) {
	case extensionSequence:
		if d.stage == stageHeaders {
			d.extendSequence(&r)
		}
	case extensionDisplay:
		d.sequence.readDisplay(&r)
		d.pan.Width, d.pan.Height = int32(16*d.sequence.displayed.Num), int32(16*d.sequence.displayed.Den)
	case extensionQuantMatrix:
		d.coding.readMatrices(&r)
	case extensionPictureDisplay:
		d.readPan(&r)
	case extensionPicture:
		if d.stage == stagePicture {
			d.coding.extendPicture(&r, d.isReady)
		}
	}
}

// readGroup reads the header of a group of pictures.
//
// Parameters:
//   - data: the data after the start code.
func (d *decoder) readGroup(data []byte) {
	r := bitio.NewReader(data)
	d.timecode = int64(r.Bits(25))
	d.isClosedGroup = r.Flag()
	d.isFirstField = false
	d.isSynchronous = true
}
