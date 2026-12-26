// H.261 parser
// Copyright (c) 2002-2004 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libavcodec/h261_parser.c in FFmpeg 9.1.

// Package h261 contains the parser for H.261 video.
package h261

import (
	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

func init() {
	avcodec.RegisterParser(&avcodec.ParserDescriptor{
		Name: "h261", Codecs: []avcodec.ID{avcodec.H261}, New: func() avcodec.FrameParser { return &parser{} },
	})
}

// headerSize is larger than the header of a picture.
const headerSize = 64

// parser finds the pictures in a stream.
type parser struct {
	combiner avcodec.Combiner
	header   []byte // The start of the last picture.
}

// Parse implements [avcodec.FrameParser].
func (h *parser) Parse(p *avcodec.Parser, _ *avcodec.Parameters, data []byte) ([]byte, int) {
	frame, used := h.combiner.Split(p, data, h.findEnd)
	if len(frame) > 0 {
		h.header = append(h.header[:0], frame[:min(len(frame), headerSize)]...)
	}
	return frame, used
}

// Describe implements [avcodec.Describer].
func (h *parser) Describe(stream *avcodec.Parameters) bool {
	// These properties are the same for each stream.
	stream.FrameRate = avutil.Rational{Num: 30000, Den: 1001}
	stream.PixelFormat = avutil.PixelFormatYUV420P
	r := bitio.NewReader(h.header)
	for r.Peek(20) != 0x10 {
		if r.Skip(1); r.Left() < 24 {
			return false
		}
	}
	r.Skip(20 + 5 + 3)
	stream.Width, stream.Height = 176, 144
	if r.Flag() {
		stream.Width, stream.Height = 352, 288
	}
	return true
}

// isStart tells if the last bytes contain the start code of a picture. The code can start at each bit.
//
// Parameters:
//   - state: the last bytes.
func isStart(state uint32) bool {
	if state&0xFF0000 != 0 {
		return false // These bits are zero for each position of the code.
	}
	for shift := range 8 {
		if state>>shift&0xFFFFF0 == 0x100 {
			return true
		}
	}
	return false
}

// findEnd returns the position of the end of the frame, or [avcodec.NotFound].
//
// Parameters:
//   - data: the bytes after those of the last call.
func (h *parser) findEnd(data []byte) int {
	c := &h.combiner
	for i, b := range data {
		c.State = c.State<<8 | uint32(b)
		if !isStart(c.State) {
			continue
		}
		if !c.Started {
			c.Started = true
			continue
		}
		c.Started, c.State = false, c.State>>24+0xFF00
		return i - 2
	}
	return avcodec.NotFound
}
