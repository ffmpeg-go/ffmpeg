// MPEG-4 video parser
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

// Ported to Go from libavcodec/mpeg4video_parser.c in FFmpeg 9.1.

package mpeg4video

import (
	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	avcodec.RegisterParser(&avcodec.ParserDescriptor{
		Name: "mpeg4video", Codecs: []avcodec.ID{avcodec.MPEG4}, New: func() avcodec.FrameParser { return &parser{} },
	})
}

// clock is the number of time units in a second for the times that the parser calculates.
const clock = 1200000

// parser finds the pictures in a stream.
type parser struct {
	combiner avcodec.Combiner
	headers  Headers
	started  bool // The parser read the extradata.
}

// Parse implements [avcodec.FrameParser].
func (m *parser) Parse(p *avcodec.Parser, stream *avcodec.Parameters, data []byte) ([]byte, int) {
	frame, used := m.combiner.Split(p, data, m.findEnd)
	if len(frame) > 0 || used >= 0 && p.Complete {
		m.readHeaders(p, stream, frame)
	}
	return frame, used
}

// findEnd returns the position of the end of the picture, or [avcodec.NotFound].
//
// Parameters:
//   - data: the bytes after those of the last call.
func (m *parser) findEnd(data []byte) int {
	c := &m.combiner
	if len(data) == 0 {
		if c.Started {
			return 0
		}
		return avcodec.NotFound
	}
	for i, state := range c.Codes(data, 1) {
		code := uint32(state)
		switch {
		case !c.Started:
			c.Started = code == codePicture
		case code != codeSlice && code != codeExtension:
			c.Started, c.State64 = false, ^uint64(0)
			return i - 3
		}
	}
	return avcodec.NotFound
}

// readHeaders reads the headers of a picture.
//
// Parameters:
//   - p: the parser. The function sets the fields that describe the frame.
//   - stream: the format of the stream.
//   - data: the frame.
func (m *parser) readHeaders(p *avcodec.Parser, stream *avcodec.Parameters, data []byte) {
	h := &m.headers
	if !m.started && len(stream.Extradata) > 0 {
		_ = h.Read(stream, stream.Extradata, true) // The packets can contain correct headers.
	}
	m.started = true
	err := h.Read(stream, data, false)
	if len(data) > 0 { // The extradata does not change the delay. This gives the same start times as FFmpeg.
		stream.VideoDelay = 1
		if h.LowDelay {
			stream.VideoDelay = 0
		}
	}
	if stream.Width == 0 || stream.Height == 0 {
		stream.Width, stream.Height = h.Width, h.Height
	}
	if units := h.FrameRate.Num; p.CodecTimes && err == nil && units > 0 {
		p.PTS = avutil.RescaleTime(h.Time, avutil.Rational{Num: 1, Den: units}, avutil.Rational{Num: 1, Den: clock})
	}
	p.Picture = h.Picture
}

// Describe implements [avcodec.Describer].
func (m *parser) Describe(stream *avcodec.Parameters) bool {
	h := &m.headers
	stream.Color.Location = avutil.ChromaLeft
	if h.Width == 0 || h.pictures == 0 {
		return false
	}
	stream.Width, stream.Height = h.Width, h.Height
	if !h.layer.studio {
		stream.PixelFormat = avutil.PixelFormatYUV420P
	}
	if h.layer.objectType == 0 && !h.layer.hasControl && !h.hasDivX && h.pictures == 1 {
		h.LowDelay = true // Some old encoders do not write this information.
		stream.VideoDelay = 0
	}
	return true
}
