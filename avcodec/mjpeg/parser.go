// MJPEG parser
// Copyright (c) 2000, 2001 Fabrice Bellard
// Copyright (c) 2003 Alex Beregszaszi
// Copyright (c) 2003-2004 Michael Niedermayer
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

// Ported to Go from libavcodec/mjpeg_parser.c in FFmpeg 9.1.

// Package mjpeg contains the parser for motion JPEG video, the encoder for lossless JPEG, and the headers and the Huffman codes
// that all JPEG encoders use.
package mjpeg

import "github.com/avsuite-go/ffmpeg/avcodec"

func init() {
	avcodec.RegisterParser(&avcodec.ParserDescriptor{
		Name: "mjpeg", Codecs: []avcodec.ID{avcodec.MJPEG, avcodec.JPEGLS}, New: func() avcodec.FrameParser { return &parser{} },
	})
}

// parser finds the pictures in a stream.
type parser struct {
	combiner avcodec.Combiner
	skip     int    // The number of bytes in the present segment that are left.
	picture  header // The header of the last picture.
}

// Parse implements [avcodec.FrameParser].
func (m *parser) Parse(p *avcodec.Parser, _ *avcodec.Parameters, data []byte) ([]byte, int) {
	frame, used := m.combiner.Split(p, data, m.findEnd)
	if len(frame) > 0 {
		m.picture.read(frame)
	}
	return frame, used
}

// Describe implements [avcodec.Describer].
func (m *parser) Describe(stream *avcodec.Parameters) bool { return m.picture.describe(stream) }

// findEnd returns the position of the end of the picture, or [avcodec.NotFound].
//
// Parameters:
//   - data: the bytes after those of the last call.
func (m *parser) findEnd(data []byte) int {
	if len(data) == 0 {
		if m.combiner.Started {
			return 0
		}
		return avcodec.NotFound
	}
	state := m.combiner.State
	for i := 0; i < len(data); {
		state = state<<8 | uint32(data[i])
		// The state has a marker and its length, or the start marker and the first byte of the next marker.
		if marker := state >> 16; marker >= 0xFFC0 && marker <= 0xFFFE {
			switch {
			case marker == 0xFFD8 && state&0xFFFF >= 0xFFC0:
				if m.combiner.Started {
					m.combiner.Started, m.combiner.State = false, 0
					return i - 3
				}
				m.combiner.Started = true
				i++
				continue
			case marker == 0xFFD9 && m.combiner.Started && state&0xFFFF != 0xFFD8:
				state = 0xFFD900 | state&0xFF
			case marker < 0xFFD0 || marker > 0xFFD9:
				m.skip = int(state&0xFFFF) - 1
			}
		}
		if m.skip <= 0 {
			i++
			continue
		}
		size := min(len(data)-i, m.skip)
		i += size
		m.skip -= size
		state = 0
	}
	m.combiner.State = state
	return avcodec.NotFound
}
