// Header of ADTS
// Copyright (c) 2003 Fabrice Bellard
// Copyright (c) 2003 Michael Niedermayer
// Copyright (c) 2009 Alex Converse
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

// Ported to Go from libavcodec/adts_header.c in FFmpeg 9.1.

// Package aac contains the parts for Advanced Audio Coding.
package aac

import (
	"fmt"

	"github.com/avsuite-go/ffmpeg/avcodec/mpeg4audio"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// ADTSHeaderSize is the number of bytes in an ADTS header without a checksum.
const ADTSHeaderSize = 7

// ADTSHeader is the header that a frame has if the file format does not give a configuration.
type ADTSHeader struct {
	Object        mpeg4audio.ObjectType
	ChannelConfig int // Zero if the frame contains a program configuration.
	RateIndex     int
	SampleRate    int
	HasChecksum   bool
	Blocks        int // The number of blocks with 1024 samples.
	FrameSize     int // The number of bytes in the frame with its header.
	BitRate       int
}

// ParseADTSHeader reads the header of a frame.
//
// Parameters:
//   - data: the start of the frame.
func ParseADTSHeader(data []byte) (h ADTSHeader, err error) {
	if len(data) < ADTSHeaderSize {
		return h, fmt.Errorf("the ADTS header is not complete: %w", avutil.ErrInvalidData)
	}
	r := bitio.NewReader(data[:ADTSHeaderSize])
	if r.Bits(12) != 0xFFF {
		return h, fmt.Errorf("the ADTS header has no synchronization word: %w", avutil.ErrInvalidData)
	}
	r.Skip(3) // The version and the layer.
	h.HasChecksum = !r.Flag()
	h.Object = mpeg4audio.ObjectType(r.Bits(2) + 1)
	h.RateIndex = int(r.Bits(4))
	if h.SampleRate = mpeg4audio.SampleRates[h.RateIndex]; h.SampleRate == 0 {
		return h, fmt.Errorf("invalid number %d for the sample rate: %w", h.RateIndex, avutil.ErrInvalidData)
	}
	r.Skip(1)
	h.ChannelConfig = int(r.Bits(3))
	r.Skip(4) // Information about the copyright.
	if h.FrameSize = int(r.Bits(13)); h.FrameSize < ADTSHeaderSize {
		return h, fmt.Errorf("invalid frame size %d: %w", h.FrameSize, avutil.ErrInvalidData)
	}
	r.Skip(11) // The state of the buffer.
	h.Blocks = int(r.Bits(2)) + 1
	h.BitRate = h.FrameSize * 8 * h.SampleRate / (h.Blocks * 1024)
	return h, nil
}
