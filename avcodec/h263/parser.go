// H.263 parser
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

// Ported to Go from libavcodec/h263_parser.c in FFmpeg 9.1.

// Package h263 contains the parser for H.263 video.
package h263

import (
	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	avcodec.RegisterParser(&avcodec.ParserDescriptor{
		Name: "h263", Codecs: []avcodec.ID{avcodec.H263}, New: func() avcodec.FrameParser { return &parser{} },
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
	if !readPicture(stream, h.header) {
		return false
	}
	stream.PixelFormat, stream.Color.Location = avutil.PixelFormatYUV420P, avutil.ChromaCenter
	return true
}

// findEnd returns the position of the end of the frame, or [avcodec.NotFound].
//
// Parameters:
//   - data: the bytes after those of the last call.
func (h *parser) findEnd(data []byte) int {
	c := &h.combiner
	for i, b := range data {
		c.State = c.State<<8 | uint32(b)
		if c.State>>10 != 0x20 { // The start code of a picture has 22 bits.
			continue
		}
		if !c.Started {
			c.Started = true
			continue
		}
		c.Started, c.State = false, 0xFFFFFFFF
		return i - 3
	}
	return avcodec.NotFound
}
