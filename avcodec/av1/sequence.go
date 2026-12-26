// Sequence header of AV1
// Copyright (c) 2018 James Almer <jamrial@gmail.com>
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

// Ported to Go from libavformat/av1.c in FFmpeg 9.1.

package av1

import (
	"fmt"

	"github.com/ffmpeg-go/ffmpeg/avutil"
	"github.com/ffmpeg-go/ffmpeg/internal/bitio"
)

// These are the profiles.
const (
	profileMain         = 0
	profileHigh         = 1
	profileProfessional = 2
)

// Sequence is the part of a sequence header that describes the format of the video.
type Sequence struct {
	Profile, Level, Tier  uint8
	BitDepth              uint8
	Monochrome            bool
	HalfWidth, HalfHeight bool // The size of the chroma planes relative to the luma plane.
	SamplePosition        uint8
	HasColor              bool // The next 3 fields are in the header. If not, they contain the values for unknown colors.
	Primaries             avutil.ColorPrimaries
	Transfer              avutil.ColorTransfer
	Space                 avutil.ColorSpace
	FullRange             bool
}

// FindSequence reads the first sequence header of a stream.
//
// Parameters:
//   - data: the stream.
func FindSequence(data []byte) (Sequence, error) {
	for u, err := range Units(data) {
		if err != nil {
			return Sequence{}, err
		}
		if u.Type == SequenceHeader {
			return ParseSequence(u.Payload)
		}
	}
	return Sequence{}, fmt.Errorf("there is no AV1 sequence header: %w", avutil.ErrInvalidData)
}

// ParseSequence reads the payload of a sequence header.
//
// Parameters:
//   - payload: the payload.
func ParseSequence(payload []byte) (s Sequence, err error) {
	size := bitLength(payload)
	r := bitio.NewReader(payload[:(size+7)/8])
	s.Profile = uint8(r.Bits(3))
	r.Skip(1) // The stream is one picture.
	reduced := r.Flag()
	if reduced {
		s.Level = uint8(r.Bits(5))
	} else {
		s.readOperatingPoints(&r)
	}
	widthBits, heightBits := int(r.Bits(4))+1, int(r.Bits(4))+1
	r.Skip(widthBits + heightBits)
	if !reduced && r.Flag() {
		r.Skip(4 + 3) // The sizes of the frame numbers.
	}
	r.Skip(3) // The size of a superblock and the intra tools.
	if !reduced {
		skipTools(&r)
	}
	r.Skip(3) // Super resolution, the directional filter, and the restoration.
	s.readColor(&r)
	r.Skip(1) // Film grain.
	if r.Position() != size {
		return s, fmt.Errorf("the size of the AV1 sequence header is not correct: %w", avutil.ErrInvalidData)
	}
	return s, nil
}

// readOperatingPoints reads the times and the operating points. The level and the tier come from the first point.
//
// Parameters:
//   - r: the header.
func (s *Sequence) readOperatingPoints(r *bitio.Reader) {
	delayBits, hasModel := 0, false
	if r.Flag() { // The header has the unit of time.
		r.Skip(32 + 32)
		if r.Flag() {
			r.UE() // The duration of a picture.
		}
		if hasModel = r.Flag(); hasModel {
			delayBits = int(r.Bits(5)) + 1
			r.Skip(32 + 5 + 5)
		}
	}
	hasDelay := r.Flag()
	for i := range int(r.Bits(5)) + 1 {
		r.Skip(12)
		level, tier := uint8(r.Bits(5)), uint8(0)
		if level > 7 {
			tier = uint8(r.Bit())
		}
		if hasModel && r.Flag() {
			r.Skip(2*delayBits + 1)
		}
		if hasDelay && r.Flag() {
			r.Skip(4)
		}
		if i == 0 {
			s.Level, s.Tier = level, tier
		}
	}
}

// skipTools reads the flags of the tools for inter prediction.
//
// Parameters:
//   - r: the header.
func skipTools(r *bitio.Reader) {
	r.Skip(4)
	orderHint := r.Flag()
	if orderHint {
		r.Skip(2)
	}
	if screenContent := r.Flag() || r.Flag(); screenContent && !r.Flag() {
		r.Skip(1)
	}
	if orderHint {
		r.Skip(3)
	}
}

// readColor reads the format of the samples and the colors.
//
// Parameters:
//   - r: the header.
func (s *Sequence) readColor(r *bitio.Reader) {
	high := r.Flag()
	twelve := s.Profile == profileProfessional && high && r.Flag()
	switch s.BitDepth = 8; {
	case twelve:
		s.BitDepth = 12
	case high:
		s.BitDepth = 10
	}
	s.Monochrome = s.Profile != profileHigh && r.Flag()
	if s.HasColor = r.Flag(); s.HasColor {
		s.Primaries = avutil.FromColorCode[avutil.ColorPrimaries](int(r.Bits(8)))
		s.Transfer = avutil.FromColorCode[avutil.ColorTransfer](int(r.Bits(8)))
		s.Space = avutil.FromColorCode[avutil.ColorSpace](int(r.Bits(8)))
	}
	switch {
	case s.Monochrome:
		s.FullRange, s.HalfWidth, s.HalfHeight = r.Flag(), true, true
		return
	case s.Primaries == avutil.PrimariesBT709 && s.Transfer == avutil.TransferIEC6196621 && s.Space == avutil.SpaceRGB:
	default:
		s.FullRange = r.Flag()
		switch {
		case s.Profile == profileMain:
			s.HalfWidth, s.HalfHeight = true, true
		case s.Profile == profileHigh:
		case twelve:
			s.HalfWidth = r.Flag()
			s.HalfHeight = s.HalfWidth && r.Flag()
		default:
			s.HalfWidth = true
		}
		if s.HalfWidth && s.HalfHeight {
			s.SamplePosition = uint8(r.Bits(2))
		}
	}
	r.Skip(1) // The quantizers of the two chroma planes can be different.
}
