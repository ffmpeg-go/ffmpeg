// Coded headers of VVC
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

// Ported to Go from libavcodec/cbs_h266.c, libavcodec/cbs_h266_syntax_template.c and libavcodec/vvc.h in FFmpeg 9.1.

// Package vvc contains the parser and the syntax of the headers of VVC (H.266), and the filter that changes them.
package vvc

import (
	"math/bits"
	"reflect"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/cbs"
	"github.com/avsuite-go/ffmpeg/avcodec/h2645"
	"github.com/avsuite-go/ffmpeg/avcodec/nal"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

func init() {
	cbs.Register(avcodec.VVC, func() cbs.Codec { return newSyntax() })
}

// These are the types of units.
const (
	unitTrailing       = 0
	unitStepwise       = 1
	unitDecodableLead  = 2
	unitSkippedLead    = 3
	unitRefreshLeading = 7 // An instantaneous refresh that can have leading pictures.
	unitRefresh        = 8
	unitCleanRandom    = 9
	unitGradual        = 10
	unitOperatingPoint = 12
	unitDecoding       = 13
	unitVPS            = 14
	unitSPS            = 15
	unitPPS            = 16
	unitPrefixAPS      = 17
	unitSuffixAPS      = 18
	unitPictureHeader  = 19
	unitDelimiter      = 20
	unitMessages       = 23
	unitMessagesAfter  = 24
	unitReserved       = 26
	unitUnspecified    = 28
)

// hasSlice tells if units of a type contain a slice that the program can read.
//
// Parameters:
//   - kind: the type.
func hasSlice(kind int) bool {
	return kind <= unitSkippedLead || kind >= unitRefreshLeading && kind <= unitGradual
}

// isRefresh tells if units of a type contain a slice of a picture that starts a new sequence.
//
// Parameters:
//   - kind: the type.
func isRefresh(kind int) bool { return kind == unitRefreshLeading || kind == unitRefresh }

// rawSets contains the parameter sets of a stream. The next units need them.
type rawSets struct {
	vps     [16]*RawVPS
	sps     [16]*RawSPS
	pps     [64]*RawPPS
	picture *RawPictureHeader // The header of the current picture, or nil.
}

// find returns a parameter set.
//
// Parameters:
//   - c: the coder. It stops if there is no such set.
//   - sets: the sets.
//   - name: the name of this type of parameter set.
//   - id: the number of the set.
func find[T any](c *cbs.Coder, sets []*T, name string, id int) *T {
	if sets[id] == nil {
		c.Fail("the %s parameter set %d does not exist", name, id)
	}
	return sets[id]
}

// findVPS returns a video parameter set.
//
// Parameters:
//   - c, id: refer to [find].
func (s *rawSets) findVPS(c *cbs.Coder, id int) *RawVPS { return find(c, s.vps[:], "video", id) }

// findSPS returns a sequence parameter set.
//
// Parameters:
//   - c, id: refer to [find].
func (s *rawSets) findSPS(c *cbs.Coder, id int) *RawSPS { return find(c, s.sps[:], "sequence", id) }

// findPPS returns a picture parameter set and its sequence parameter set.
//
// Parameters:
//   - c, id: refer to [find].
func (s *rawSets) findPPS(c *cbs.Coder, id int) (*RawPPS, *RawSPS) {
	pps := find(c, s.pps[:], "picture", id)
	return pps, s.findSPS(c, pps.SeqParameterSetID)
}

// replaceSPS keeps a sequence parameter set. The picture parameter sets for a different set with this number are not correct
// after it.
//
// Parameters:
//   - sps: the new set.
func (s *rawSets) replaceSPS(sps *RawSPS) {
	id := sps.SeqParameterSetID
	if old := s.sps[id]; old != nil && old != sps && !reflect.DeepEqual(old, sps) {
		for i, pps := range s.pps {
			if pps != nil && pps.SeqParameterSetID == id {
				s.pps[i] = nil
			}
		}
	}
	s.sps[id] = sps
}

// syntax is the [cbs.Codec] of VVC.
type syntax struct {
	h2645.Form

	sets rawSets
}

// newSyntax returns the state at the start of a stream.
func newSyntax() *syntax { return &syntax{Form: h2645.Form{Family: nal.VVC}} }

// Reset implements [cbs.Codec].
func (s *syntax) Reset() { s.sets = rawSets{} }

// Split implements [cbs.Codec].
func (s *syntax) Split(data []byte, header bool) ([]cbs.Unit, error) {
	if !header || len(data) == 0 || data[0] == 0 {
		return s.Form.Split(data)
	}
	r := bitio.NewReader(data)
	r.Skip(5)
	sizeBytes := int(r.Bits(2)) + 1
	if r.Flag() {
		skipProfile(&r)
	}
	lists := int(r.Bits(8))
	return s.SplitRecord(&r, sizeBytes, func() (units int, more bool) {
		if lists--; lists < 0 {
			return 0, false
		}
		r.Skip(3)
		if kind := r.Bits(5); kind == unitDecoding || kind == unitOperatingPoint {
			return 1, true
		}
		return int(r.Bits(16)), true
	})
}

// skipProfile skips the description of the stream in a configuration record (vvcC).
//
// Parameters:
//   - r: the record.
func skipProfile(r *bitio.Reader) {
	r.Skip(9)
	layers := int(r.Bits(3)) // The number of temporal layers.
	r.Skip(4 + 8 + 2)
	constraintBytes := int(r.Bits(6))
	r.Skip(2*8 + constraintBytes*8)
	if layers > 1 {
		// Each flag tells if there is a byte with the level of a temporal layer.
		flags := r.Bits(8) >> uint(9-layers)
		r.Skip(bits.OnesCount32(flags) * 8)
	}
	profiles := int(r.Bits(8))
	r.Skip(profiles*32 + 3*16)
}

// RawAUD tells the types of the slices in the next access unit.
type RawAUD struct {
	RawNALUnitHeader
	IRAPOrGDRFlag bool
	PicType       int
}

// RawPH is a unit with the header of a picture.
type RawPH struct {
	RawNALUnitHeader
	RawPictureHeader
}

// RawSlice contains a slice.
type RawSlice struct {
	RawSliceHeader
	h2645.SliceData
}

// RawSEI contains supplemental enhancement information.
type RawSEI struct {
	RawNALUnitHeader
	h2645.MessageList
}

// Read implements [cbs.Codec].
func (s *syntax) Read(c *cbs.Coder, u *cbs.Unit) {
	switch u.Type {
	case unitOperatingPoint:
		u.Content = new(RawOPI)
	case unitDecoding:
		u.Content = new(RawDCI)
	case unitVPS:
		u.Content = new(RawVPS)
	case unitSPS:
		u.Content = new(RawSPS)
	case unitPPS:
		u.Content = new(RawPPS)
	case unitPrefixAPS, unitSuffixAPS:
		u.Content = new(RawAPS)
	case unitPictureHeader:
		u.Content = new(RawPH)
	case unitDelimiter:
		u.Content = new(RawAUD)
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
	case *RawOPI:
		h.code(c)
	case *RawDCI:
		h.code(c)
	case *RawVPS:
		h.code(c)
		s.sets.vps[h.VideoParameterSetID] = h
	case *RawSPS:
		h.code(c, &s.sets)
		s.sets.replaceSPS(h)
	case *RawPPS:
		h.code(c, &s.sets)
		s.sets.pps[h.PicParameterSetID] = h
	case *RawAPS:
		h.code(c, u.Type)
	case *RawPH:
		c.Heading("Picture Header")
		h.RawNALUnitHeader.code(c, unitPictureHeader)
		h.RawPictureHeader.code(c, &s.sets)
		h2645.TrailingBits(c)
		s.sets.picture = &h.RawPictureHeader
	case *RawSlice:
		h.RawSliceHeader.code(c, &s.sets)
		h.SliceData.Code(c, u.Data)
		if h.PictureHeaderInSliceHeaderFlag {
			s.sets.picture = &h.PictureHeader
		}
	case *RawAUD:
		c.Heading("Access Unit Delimiter")
		h.RawNALUnitHeader.code(c, unitDelimiter)
		c.Flag("aud_irap_or_gdr_flag", &h.IRAPOrGDRFlag)
		c.Range(3, "aud_pic_type", &h.PicType, 0, 2)
		h2645.TrailingBits(c)
	case *RawSEI:
		if u.Type == unitMessages {
			c.Heading("Prefix Supplemental Enhancement Information")
		} else {
			c.Heading("Suffix Supplemental Enhancement Information")
		}
		h.RawNALUnitHeader.code(c, u.Type)
		h.MessageList.Code(c, h2645.VVCPayloads)
		h2645.TrailingBits(c)
	default:
		c.Fail("the elements of the unit have the type %T", u.Content)
	}
}
