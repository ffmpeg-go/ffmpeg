// Parser for AC-3 and E-AC-3
// Copyright (c) 2003 Fabrice Bellard
// Copyright (c) 2003 Michael Niedermayer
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

// Ported to Go from libavcodec/ac3_parser.c and libavcodec/aac_ac3_parser.c in FFmpeg 9.1.

package ac3

import (
	"encoding/binary"

	"github.com/avsuite-go/ffmpeg/avcodec"
)

func init() {
	avcodec.RegisterParser(&avcodec.ParserDescriptor{
		Name: "ac3", Codecs: []avcodec.ID{avcodec.AC3, avcodec.EAC3},
		New: func() avcodec.FrameParser {
			return &parser{SyncParser: avcodec.SyncParser{HeaderSize: headerSize, Sync: syncFrame}}
		},
	})
}

// parser finds the frames of a stream. An independent frame and its dependent frame are one frame for the parser.
type parser struct {
	avcodec.SyncParser
	count int64 // The number of frames.
}

// syncFrame examines a header. Refer to [avcodec.SyncParser].
func syncFrame(state uint64) (size int, needHeader, isStart bool) {
	var data [8]byte
	binary.BigEndian.PutUint64(data[:], state)
	start := data[8-headerSize:]
	if start[0] == swappedWord[0] && start[1] == swappedWord[1] {
		for i := 0; i+1 < headerSize; i += 2 {
			start[i], start[i+1] = start[i+1], start[i]
		}
	}
	h, err := ParseHeader(start)
	if err != nil {
		return 0, false, false
	}
	return h.FrameSize, true, h.FrameType != Dependent // A dependent frame can come after each frame.
}

// Parse implements [avcodec.FrameParser].
func (p *parser) Parse(parent *avcodec.Parser, stream *avcodec.Parameters, data []byte) (frame []byte, used int) {
	frame, used, hasHeader := p.Find(parent, data)
	if hasHeader {
		p.describe(parent, stream, frame)
	}
	return frame, used
}

// describe gets the format of the stream from the headers in a frame.
//
// Parameters:
//   - parent, stream: refer to [avcodec.FrameParser].
//   - frame: the frame.
func (p *parser) describe(parent *avcodec.Parser, stream *avcodec.Parameters, frame []byte) {
	start := findSync(frame)
	if start < 0 {
		return
	}
	var h Header
	for frame = frame[start:]; ; frame = frame[h.FrameSize:] {
		var err error
		if h, err = ParseHeader(frame); err != nil || h.FrameSize > len(frame) {
			return
		}
		if h.FrameSize == len(frame) {
			break
		}
	}
	if !CheckFrame(frame) {
		return // The synchronization word is not sufficient to know that this is a frame.
	}
	stream.SampleRate, stream.Service = h.SampleRate, h.AudioService()
	parent.Duration = h.Blocks * blockSize
	if h.IsEnhanced() {
		stream.ID = avcodec.EAC3
	}
	p.count++
	if stream.ID != avcodec.EAC3 { // The decoder finds these values for E-AC-3, because a dependent frame can change them.
		stream.Layout = h.Layout
		stream.BitRate += (h.BitRate - stream.BitRate) / p.count
	}
}
