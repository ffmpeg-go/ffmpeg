// Coded headers of H.264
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

// Ported to Go from libavcodec/cbs_h264.c and libavcodec/cbs_h264_syntax_template.c in FFmpeg 9.1.

package h264

import (
	"fmt"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/cbs"
	"github.com/avsuite-go/ffmpeg/avcodec/h2645"
	"github.com/avsuite-go/ffmpeg/avcodec/nal"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

func init() {
	cbs.Register(avcodec.H264, func() cbs.Codec { return newSyntax() })
}

// rawSets contains the parameter sets of a stream. The next units need them.
type rawSets struct {
	sps       [mostSPS]*RawSPS
	pps       [mostPPS]*RawPPS
	activeSPS *RawSPS // The set of the current picture, or nil.
}

// findSPS returns a sequence parameter set.
//
// Parameters:
//   - c: the coder. It stops if there is no such set.
//   - id: the number of the set.
func (s *rawSets) findSPS(c *cbs.Coder, id int) *RawSPS {
	if s.sps[id] == nil {
		c.Fail("the sequence parameter set %d does not exist", id)
	}
	return s.sps[id]
}

// activate returns the parameter sets of a picture and makes them active.
//
// Parameters:
//   - c: the coder. It stops if there are no such sets.
//   - id: the number of the picture parameter set.
func (s *rawSets) activate(c *cbs.Coder, id int) (*RawSPS, *RawPPS) {
	pps := s.pps[id]
	if pps == nil {
		c.Fail("the picture parameter set %d does not exist", id)
	}
	s.activeSPS = s.findSPS(c, pps.SeqParameterSetID)
	return s.activeSPS, pps
}

// likelySPS returns the active sequence parameter set. If no set is active, and there is only one, the function returns that
// one.
//
// Parameters:
//   - c: the coder. It stops if there is no such set.
func (s *rawSets) likelySPS(c *cbs.Coder) (sps *RawSPS) {
	if s.activeSPS != nil {
		return s.activeSPS
	}
	for _, candidate := range s.sps {
		if candidate == nil {
			continue
		}
		if sps != nil {
			c.Fail("no sequence parameter set is active")
		}
		sps = candidate
	}
	if sps == nil {
		c.Fail("no sequence parameter set is active")
	}
	return sps
}

// addSPS keeps a sequence parameter set.
//
// Parameters:
//   - sps: the set.
func (s *rawSets) addSPS(sps *RawSPS) {
	target := &s.sps[sps.SeqParameterSetID]
	if *target == s.activeSPS {
		s.activeSPS = nil
	}
	*target = sps
}

// syntax is the [cbs.Codec] of H.264.
type syntax struct {
	h2645.Form

	sets      rawSets
	lastSlice int // The type of the last unit with a slice of a main picture, or 0.
	messages  h2645.Payloads
}

// newSyntax returns the state at the start of a stream.
func newSyntax() *syntax {
	s := &syntax{Form: h2645.Form{Family: nal.H264}}
	s.messages = s.payloads()
	return s
}

// Reset implements [cbs.Codec].
func (s *syntax) Reset() { s.sets, s.lastSlice = rawSets{}, 0 }

// Split implements [cbs.Codec].
func (s *syntax) Split(data []byte, header bool) ([]cbs.Unit, error) {
	if !header || len(data) == 0 || data[0] == 0 {
		return s.Form.Split(data)
	}
	const smallest, version = 6, 1
	if len(data) < smallest || data[0] != version {
		return nil, fmt.Errorf("the configuration record (avcC) is not correct: %w", avutil.ErrInvalidData)
	}
	r := bitio.NewReader(data)
	r.Skip(4*8 + 6)
	sizeBytes := int(r.Bits(2)) + 1
	list := 0
	return s.SplitRecord(&r, sizeBytes, func() (units int, more bool) {
		switch list++; list {
		case 1:
			r.Skip(3)
			return int(r.Bits(5)), true // The sequence parameter sets.
		case 2:
			return int(r.Bits(8)), true // The picture parameter sets.
		}
		return 0, false
	})
}

// RawAUD tells the types of the slices in the next picture.
type RawAUD struct {
	RawNALUnitHeader
	PrimaryPicType int
}

// RawFiller contains bytes that only make the stream longer.
type RawFiller struct {
	RawNALUnitHeader
	Size int
}

// Read implements [cbs.Codec].
func (s *syntax) Read(c *cbs.Coder, u *cbs.Unit) {
	switch u.Type {
	case unitSPS:
		u.Content = new(RawSPS)
	case unitSPSExtension:
		u.Content = new(RawSPSExtension)
	case unitPPS:
		u.Content = new(RawPPS)
	case unitSlice, unitKeySlice, unitAuxiliarySlice:
		u.Content = new(RawSlice)
	case unitDelimiter:
		u.Content = new(RawAUD)
	case unitMessages:
		u.Content = new(RawSEI)
	case unitFiller:
		u.Content = new(RawFiller)
	case unitEndSequence, unitEndStream:
		u.Content = new(RawNALUnitHeader)
	default:
		c.Stop(cbs.ErrSkip)
	}
	s.code(c, u)
}

// Write implements [cbs.Codec].
func (s *syntax) Write(c *cbs.Coder, u *cbs.Unit) {
	s.code(c, u)
	u.Padding = -c.Position() & 7
	c.WriteBits(u.Padding, 0)
	u.Data = c.Take()
}

// code codes the elements of a unit.
//
// Parameters:
//   - c: the coder.
//   - u: the unit.
func (s *syntax) code(c *cbs.Coder, u *cbs.Unit) {
	switch h := u.Content.(type) {
	case *RawSPS:
		h.code(c)
		s.sets.addSPS(h)
	case *RawSPSExtension:
		h.code(c)
	case *RawPPS:
		h.code(c, &s.sets)
		s.sets.pps[h.PicParameterSetID] = h
	case *RawSlice:
		h.RawSliceHeader.code(c, s)
		h.SliceData.Code(c, u.Data)
	case *RawAUD:
		c.Heading("Access Unit Delimiter")
		h.RawNALUnitHeader.code(c)
		c.U(3, "primary_pic_type", &h.PrimaryPicType)
		h2645.TrailingBits(c)
	case *RawSEI:
		c.Heading("Supplemental Enhancement Information")
		h.RawNALUnitHeader.code(c)
		h.MessageList.Code(c, s.messages)
		h2645.TrailingBits(c)
	case *RawFiller:
		c.Heading("Filler Data")
		h.RawNALUnitHeader.code(c)
		h2645.FillerData(c, &h.Size)
		h2645.TrailingBits(c)
	case *RawNALUnitHeader:
		if u.Type == unitEndSequence {
			c.Heading("End of Sequence")
		} else {
			c.Heading("End of Stream")
		}
		h.code(c)
	default:
		c.Fail("the elements of the unit have the type %T", u.Content)
	}
}

// Discards implements [cbs.Discarder].
func (s *syntax) Discards(u *cbs.Unit, level avcodec.Discard) bool {
	switch u.Type {
	case unitSlice, unitKeySlice, unitAuxiliarySlice:
	default:
		return false
	}
	if level >= avcodec.DiscardAll || level >= avcodec.DiscardNonKey && u.Type != unitKeySlice {
		return true
	}
	h, ok := u.Content.(*RawSlice)
	if !ok {
		return false
	}
	kind := h.SliceType % sliceTypes
	return level >= avcodec.DiscardUnreferenced && h.NALRefIDC == 0 ||
		level >= avcodec.DiscardBidirectional && kind == sliceB ||
		level >= avcodec.DiscardNonIntra && kind != sliceI && kind != sliceSI
}
