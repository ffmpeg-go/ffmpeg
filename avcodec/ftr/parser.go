// FTR Voice parser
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

// Ported to Go from libavcodec/ftr_parser.c in FFmpeg 9.1.

package ftr

import (
	"encoding/binary"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/aac"
	"github.com/avsuite-go/ffmpeg/avcodec/mpeg4audio"
)

// frameSamples is the number of samples for each channel in a frame.
const frameSamples = 1024

func init() {
	avcodec.RegisterParser(&avcodec.ParserDescriptor{
		Name: "ftr", Codecs: []avcodec.ID{"ftr"}, New: func() avcodec.FrameParser { return new(parser) },
	})
}

// parser joins the AAC frames that contain all channels.
type parser struct {
	avcodec.Combiner
	rest     int  // The number of bytes to the last byte of the AAC frame, or zero if the parser looks for a header.
	channels int  // The number of channels in the AAC frames.
	isLast   bool // The present AAC frame is the last one of the packet.
}

// Parse implements [avcodec.FrameParser].
func (p *parser) Parse(parent *avcodec.Parser, stream *avcodec.Parameters, data []byte) (frame []byte, used int) {
	return p.Split(parent, data, func(data []byte) int {
		for i, v := range data {
			if p.rest > 0 {
				if p.rest--; p.rest > 0 {
					continue
				}
				if p.isLast {
					p.isLast = false
					parent.Duration, parent.Key = frameSamples, avcodec.KeyYes
					return i
				}
			}
			p.State64 = p.State64<<8 | uint64(v)
			var state [8]byte
			binary.BigEndian.PutUint64(state[:], p.State64)
			header, err := aac.ParseADTSHeader(state[len(state)-aac.ADTSHeaderSize:])
			if err != nil {
				continue
			}
			p.rest = header.FrameSize - (aac.ADTSHeaderSize - 1)
			if p.channels += mpeg4audio.Channels(header.ChannelConfig); p.channels >= stream.Layout.Channels {
				p.channels, p.isLast = 0, true
			}
		}
		return avcodec.NotFound
	})
}
