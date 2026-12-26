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

// Ported to Go from libavformat/av1.c and libavcodec/cbs_av1.c in FFmpeg 9.1.

package av1

import (
	"fmt"

	"github.com/avsuite-go/ffmpeg/avcodec/cbs"
	"github.com/avsuite-go/ffmpeg/avutil"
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
	FullRange             bool // It is false for the color space sRGB, because the header has no value for it.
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
func ParseSequence(payload []byte) (Sequence, error) {
	var raw RawSequenceHeader
	c := cbs.NewReader(payload)
	if err := cbs.Try(func() { new(syntax).sequenceHeaderOBU(c, &raw) }); err != nil {
		return Sequence{}, err
	}
	if c.Position() != bitLength(payload) {
		return Sequence{}, fmt.Errorf("the size of the AV1 sequence header is not correct: %w", avutil.ErrInvalidData)
	}
	color := &raw.ColorConfig
	s := Sequence{
		Profile: uint8(raw.SeqProfile), Level: uint8(raw.SeqLevelIdx[0]), BitDepth: uint8(color.bitDepth()),
		Monochrome: color.MonoChrome, HalfWidth: color.SubsamplingX, HalfHeight: color.SubsamplingY,
		SamplePosition: uint8(color.ChromaSamplePosition), HasColor: color.ColorDescriptionPresentFlag,
		Primaries: avutil.FromColorCode[avutil.ColorPrimaries](color.ColorPrimaries),
		Transfer:  avutil.FromColorCode[avutil.ColorTransfer](color.TransferCharacteristics),
		Space:     avutil.FromColorCode[avutil.ColorSpace](color.MatrixCoefficients), FullRange: color.ColorRange && !color.isSRGB(),
	}
	if raw.SeqTier[0] {
		s.Tier = 1
	}
	return s, nil
}

// bitDepth returns the number of bits in a sample.
func (h *RawColorConfig) bitDepth() int {
	switch {
	case h.TwelveBit:
		return 12
	case h.HighBitdepth:
		return 10
	}
	return 8
}

// isSRGB tells if the samples are red, green and blue in the color space sRGB.
func (h *RawColorConfig) isSRGB() bool {
	const primariesBT709, transferSRGB, matrixIdentity = 1, 13, 0
	return h.ColorPrimaries == primariesBT709 && h.TransferCharacteristics == transferSRGB && h.MatrixCoefficients == matrixIdentity
}

// distance returns the number of frames between two frames, from their order hints. The result is negative if the first
// frame is before the second frame.
//
// Parameters:
//   - a, b: the order hints.
func (h *RawSequenceHeader) distance(a, b int) int {
	if !h.EnableOrderHint {
		return 0
	}
	half := 1 << h.OrderHintBitsMinus1
	return (a-b)&(half-1) - (a-b)&half
}
