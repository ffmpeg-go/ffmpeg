// Parsers for AAC
// Copyright (c) 2003 Fabrice Bellard
// Copyright (c) 2003 Michael Niedermayer
// copyright (c) 2008 Paul Kendall <paul@kcbbs.gen.nz>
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

// Ported to Go from libavcodec/aac_parser.c, libavcodec/aac_ac3_parser.c and libavcodec/latm_parser.c in FFmpeg 9.1.

package aac

import (
	"encoding/binary"

	"github.com/avsuite-go/ffmpeg/avcodec"
)

func init() {
	avcodec.RegisterParser(&avcodec.ParserDescriptor{
		Name: "aac", Codecs: []avcodec.ID{avcodec.AAC},
		New: func() avcodec.FrameParser {
			return &adtsParser{SyncParser: avcodec.SyncParser{HeaderSize: ADTSHeaderSize, Sync: syncADTS}}
		},
	})
	avcodec.RegisterParser(&avcodec.ParserDescriptor{
		Name: "aac_latm", Codecs: []avcodec.ID{avcodec.AACLATM},
		New: func() avcodec.FrameParser { return &latmParser{} },
	})
}

// adtsParser finds the frames in a stream with ADTS headers.
type adtsParser struct {
	avcodec.SyncParser
	count int64 // The number of frames.
}

// syncADTS examines a header. Refer to [avcodec.SyncParser].
func syncADTS(state uint64) (size int, needHeader, isStart bool) {
	var data [8]byte
	binary.BigEndian.PutUint64(data[:], state)
	h, err := ParseADTSHeader(data[8-ADTSHeaderSize:])
	if err != nil {
		return 0, false, false
	}
	return h.FrameSize, false, true
}

// Parse implements [avcodec.FrameParser].
func (p *adtsParser) Parse(parent *avcodec.Parser, stream *avcodec.Parameters, data []byte) (frame []byte, used int) {
	parent.Key = avcodec.KeyUnknown
	frame, used, hasHeader := p.Find(parent, data)
	if !hasHeader {
		return frame, used
	}
	h, err := ParseADTSHeader(frame)
	if err != nil {
		return frame, used
	}
	// The sample rate, the number of channels and the number of samples are not reliable, because the header does not
	// tell that the frame uses spectral band replication. The bit rate is correct.
	if !stream.Profile.Known() {
		stream.Profile = avcodec.KnownGrade(int(h.Object) - 1)
	}
	parent.Key = avcodec.KeyYes
	p.count++
	stream.BitRate += (int64(h.BitRate) - stream.BitRate) / p.count
	return frame, used
}

// These values are for the 3 bytes at the start of a LATM frame.
const (
	latmHeader   = 0x56E000
	latmMask     = 0xFFE000
	latmSizeMask = 0x001FFF

	latmHeaderSize = 3
)

// latmParser finds the frames in a stream with LATM headers.
type latmParser struct {
	avcodec.Combiner
	count int // The number of bytes of the frame that the parser examined, without the header.
}

// Parse implements [avcodec.FrameParser].
func (p *latmParser) Parse(parent *avcodec.Parser, _ *avcodec.Parameters, data []byte) (frame []byte, used int) {
	if parent.Complete {
		return data, len(data)
	}
	next := p.findEnd(data)
	frame, complete := p.Combine(next, data)
	if !complete {
		return nil, len(data)
	}
	return frame, max(next, 0)
}

// findEnd returns the position after the present frame, or [avcodec.NotFound].
//
// Parameters:
//   - data: the next bytes. They are empty at the end of the stream.
func (p *latmParser) findEnd(data []byte) int {
	for i := 0; i < len(data) && !p.Started; i++ {
		p.State = p.State<<8 | uint32(data[i])
		if p.State&latmMask == latmHeader {
			p.count, p.Started = -(i + 1), true
		}
	}
	if p.Started {
		if len(data) == 0 {
			return 0
		}
		if left := int(p.State&latmSizeMask) - p.count; left <= len(data) {
			p.Started, p.State = false, 0xFFFFFFFF
			return left
		}
	}
	p.count += len(data)
	return avcodec.NotFound
}
