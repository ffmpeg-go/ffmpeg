// MISC4 parser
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


// Ported to Go from libavcodec/misc4_parser.c in FFmpeg 9.1.

package simpleaudio

import "github.com/avsuite-go/ffmpeg/avcodec"

func init() {
	avcodec.RegisterParser(&avcodec.ParserDescriptor{
		Name: "misc4", Codecs: []avcodec.ID{"misc4"}, New: func() avcodec.FrameParser { return new(misc4Parser) },
	})
}

// misc4Parser finds the limits of the frames of Micronas SC-4. Each frame starts with a marker.
type misc4Parser struct{ avcodec.Combiner }

// Parse implements [avcodec.FrameParser].
func (p *misc4Parser) Parse(parent *avcodec.Parser, stream *avcodec.Parameters, data []byte) (frame []byte, used int) {
	marker := uint32(0)
	switch stream.SampleRate {
	case 8000, 11025:
		marker = 0x11B
	case 16000, 32000:
		marker = 0x2B2
	}
	return p.Split(parent, data, func(data []byte) int {
		for i, v := range data {
			if p.State = p.State<<8 | uint32(v); p.State == marker && i > 3 {
				return i - 3
			}
		}
		return avcodec.NotFound
	})
}
