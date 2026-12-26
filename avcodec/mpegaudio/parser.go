// MPEG Audio parser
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

// Ported to Go from libavcodec/mpegaudio_parser.c in FFmpeg 9.1.

package mpegaudio

import (
	"bytes"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	avcodec.RegisterParser(&avcodec.ParserDescriptor{
		Name: "mpegaudio", Codecs: []avcodec.ID{MP1, MP2, MP3, MP3ADU},
		New: func() avcodec.FrameParser { return &parser{} },
	})
}

// sameMask selects the bits of a header that are the same in all frames of a stream.
const sameMask = 0xffe00000 | 3<<17 | 3<<10 | 3<<19

// These are the sizes of tags at the end of a file.
const (
	id3v1Size     = 128
	apeFooterSize = 32
)

// parser finds the frames of a stream.
type parser struct {
	avcodec.Combiner
	left      int    // The number of bytes that remain in the frame.
	header    uint32 // The last header.
	count     int    // The number of headers that agree with each other. It is negative after an incorrect one.
	noBitRate bool   // The stream had no bit rate, so the parser calculates it.
}

// Parse implements [avcodec.FrameParser].
func (p *parser) Parse(parent *avcodec.Parser, stream *avcodec.Parameters, data []byte) (frame []byte, used int) {
	next, state := avcodec.NotFound, p.State
	// As in FFmpeg, the search for headers continues after the header of a complete frame. The result is that such a stream
	// does not change its codec.
	for i := 0; i < len(data) && (next == avcodec.NotFound || parent.Complete); {
		if p.left > 0 {
			part := min(len(data)-i, p.left)
			i += part
			p.left -= part
			state = 0
			if p.left == 0 {
				next = i
			}
			continue
		}
		state = state<<8 | uint32(data[i])
		i++
		h, err := ParseHeader(state)
		if err != nil || h.FrameSize < HeaderSize {
			if i > HeaderSize {
				p.count = -2
			}
			continue
		}
		p.readHeader(parent, stream, state, &h)
		if parent.Complete {
			p.left, next = 0, len(data)
		} else if stream.ID == MP3ADU {
			return nil, len(data) // FFmpeg also does not support this.
		}
	}
	p.State = state

	frame, complete := p.Combine(next, data)
	if !complete {
		return nil, len(data)
	}
	if len(data) == 0 {
		next = 0
	}
	if len(data) == 0 && (len(frame) >= id3v1Size && bytes.HasPrefix(frame, []byte("TAG")) ||
		len(frame) >= apeFooterSize && bytes.HasPrefix(frame, []byte("APETAGEX"))) {
		return nil, next
	}
	return frame, next
}

// readHeader gets the format of the stream from a header.
//
// Parameters:
//   - parent, stream: refer to [avcodec.FrameParser].
//   - state: the bytes of the header.
//   - h: the header.
func (p *parser) readHeader(parent *avcodec.Parser, stream *avcodec.Parameters, state uint32, h *Header) {
	id := h.ID()
	if id == MP3 && stream.ID == MP3ADU {
		id = MP3ADU
	}
	threshold := 0 // One more header is necessary to change the codec of a stream.
	if stream.ID != "" && stream.ID != id {
		threshold = 1
	}
	if state&sameMask != p.header&sameMask && p.header != 0 {
		p.count = -3
	}
	p.header = state
	p.count++
	p.left = h.FrameSize - HeaderSize
	if p.count <= threshold {
		return
	}
	stream.SampleRate, stream.Layout, stream.ID = h.SampleRate, avutil.DefaultLayout(h.Channels), id
	parent.Duration = h.Samples()
	if p.noBitRate || stream.BitRate == 0 {
		p.noBitRate = true
		stream.BitRate += (int64(h.BitRate) - stream.BitRate) / int64(p.count-threshold)
	}
}
