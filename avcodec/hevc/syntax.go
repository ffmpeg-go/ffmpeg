// Coded headers of HEVC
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

// Ported to Go from libavcodec/cbs_h265.c and libavcodec/cbs_h265_syntax_template.c in FFmpeg 9.1.

package hevc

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
	cbs.Register(avcodec.HEVC, func() cbs.Codec { return newSyntax() })
}

// rawSets contains the parameter sets of a stream. The next units need them.
type rawSets struct {
	vps       [mostVPS]*RawVPS
	sps       [mostSPS]*RawSPS
	pps       [mostPPS]*RawPPS
	activeVPS *RawVPS // The sets of the current picture, or nil.
	activeSPS *RawSPS

	// forDecoder permits some incorrect elements that do not have an effect on the pictures, as the decoder of FFmpeg does.
	forDecoder bool
}

// findVPS returns a video parameter set and makes it active.
//
// Parameters:
//   - c: the coder. It stops if there is no such set.
//   - id: the number of the set.
func (s *rawSets) findVPS(c *cbs.Coder, id int) *RawVPS {
	if s.activeVPS = s.vps[id]; s.activeVPS == nil {
		c.Fail("the video parameter set %d does not exist", id)
	}
	return s.activeVPS
}

// findSPS returns a sequence parameter set and makes it active.
//
// Parameters:
//   - c: the coder. It stops if there is no such set.
//   - id: the number of the set.
func (s *rawSets) findSPS(c *cbs.Coder, id int) *RawSPS {
	if s.sps[id] == nil {
		c.Fail("the sequence parameter set %d does not exist", id)
	}
	s.activeSPS = s.sps[id]
	return s.activeSPS
}

// currentSPS returns the active sequence parameter set.
//
// Parameters:
//   - c: the coder. It stops if there is no such set.
func (s *rawSets) currentSPS(c *cbs.Coder) *RawSPS {
	if s.activeSPS == nil {
		c.Fail("no sequence parameter set is active")
	}
	return s.activeSPS
}

// replace keeps a parameter set. If the set that it replaces is active, then no set is active.
//
// Parameters:
//   - target: the position of the set in its list.
//   - active: the active set.
//   - set: the new set.
func replace[T any](target, active **T, set *T) {
	if *target == *active {
		*active = nil
	}
	*target = set
}

// syntax is the [cbs.Codec] of HEVC.
type syntax struct {
	h2645.Form

	sets     rawSets
	messages h2645.Payloads
}

// newSyntax returns the state at the start of a stream.
func newSyntax() *syntax {
	s := &syntax{Form: h2645.Form{Family: nal.HEVC}}
	s.messages = s.payloads()
	return s
}

// Reset implements [cbs.Codec].
func (s *syntax) Reset() { s.sets = rawSets{forDecoder: s.sets.forDecoder} }

// Split implements [cbs.Codec].
func (s *syntax) Split(data []byte, header bool) ([]cbs.Unit, error) {
	if !header || len(data) == 0 || data[0] == 0 {
		return s.Form.Split(data)
	}
	const smallest, version = 23, 1
	if len(data) < smallest || data[0] != version {
		return nil, fmt.Errorf("the configuration record (hvcC) is not correct: %w", avutil.ErrInvalidData)
	}
	r := bitio.NewReader(data)
	r.Skip(21*8 + 6)
	sizeBytes := int(r.Bits(2)) + 1
	lists := int(r.Bits(8))
	return s.SplitRecord(&r, sizeBytes, func() (units int, more bool) {
		if lists--; lists < 0 {
			return 0, false
		}
		r.Skip(8) // The type of the units.
		return int(r.Bits(16)), true
	})
}

// RawAUD tells the types of the slices in the next picture.
type RawAUD struct {
	RawNALUnitHeader
	PicType int
}

// RawFiller contains bytes that only make the stream longer.
type RawFiller struct {
	RawNALUnitHeader
	Size int
}

// hasSlice tells if units of a type contain a slice that the program can read.
//
// Parameters:
//   - kind: the type.
func hasSlice(kind int) bool {
	return kind <= unitSkippedLeadRef || kind >= unitBrokenLink && kind <= unitCleanRandom
}

// Read implements [cbs.Codec].
func (s *syntax) Read(c *cbs.Coder, u *cbs.Unit) {
	switch u.Type {
	case unitVPS:
		u.Content = new(RawVPS)
	case unitSPS:
		u.Content = new(RawSPS)
	case unitPPS:
		u.Content = new(RawPPS)
	case unitDelimiter:
		u.Content = new(RawAUD)
	case unitFiller:
		u.Content = new(RawFiller)
	case unitMessages, unitMessagesAfter:
		u.Content = new(RawSEI)
	default:
		if !hasSlice(u.Type) {
			c.Stop(cbs.ErrSkip)
		}
		u.Content = new(RawSlice)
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
	case *RawVPS:
		h.code(c)
		replace(&s.sets.vps[h.VideoParameterSetID], &s.sets.activeVPS, h)
	case *RawSPS:
		h.code(c, &s.sets)
		replace(&s.sets.sps[h.SeqParameterSetID], &s.sets.activeSPS, h)
	case *RawPPS:
		h.code(c, &s.sets)
		s.sets.pps[h.PicParameterSetID] = h
	case *RawSlice:
		h.RawSliceHeader.code(c, &s.sets)
		h.SliceData.Code(c, u.Data)
	case *RawAUD:
		c.Heading("Access Unit Delimiter")
		h.RawNALUnitHeader.code(c, unitDelimiter)
		c.Range(3, "pic_type", &h.PicType, 0, 2)
		h2645.TrailingBits(c)
	case *RawSEI:
		if u.Type == unitMessages {
			c.Heading("Prefix Supplemental Enhancement Information")
		} else {
			c.Heading("Suffix Supplemental Enhancement Information")
		}
		h.RawNALUnitHeader.code(c, u.Type)
		h.MessageList.Code(c, s.messages)
		h2645.TrailingBits(c)
	case *RawFiller:
		c.Heading("Filler Data")
		h.RawNALUnitHeader.code(c, unitFiller)
		h2645.FillerData(c, &h.Size)
		h2645.TrailingBits(c)
	default:
		c.Fail("the elements of the unit have the type %T", u.Content)
	}
}

// Discards implements [cbs.Discarder].
func (s *syntax) Discards(u *cbs.Unit, level avcodec.Discard) bool {
	if !hasSlice(u.Type) {
		return false
	}
	if u.Type >= unitBrokenLink { // The picture is a point of random access.
		return level >= avcodec.DiscardAll
	}
	if level >= avcodec.DiscardNonKey {
		return true
	}
	h, ok := u.Content.(*RawSlice)
	if !ok {
		return false
	}
	// No other picture of the same temporal layer uses a picture with an even type.
	return level >= avcodec.DiscardUnreferenced && u.Type%2 == 0 ||
		level >= avcodec.DiscardBidirectional && h.SliceType == sliceB ||
		level >= avcodec.DiscardNonIntra && h.SliceType != sliceI
}
