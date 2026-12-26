// PCM codecs
// Copyright (c) 2001 Fabrice Bellard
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

// Ported to Go from libavcodec/pcm.c in FFmpeg 9.1.

package discpcm

import (
	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiodec"
)

// lxfPair is the number of bytes in a pair of samples of Leitch LXF.
const lxfPair = 5

func init() {
	audiodec.Register(audiodec.Codec{
		Name: "pcm_lxf", LongName: "PCM signed 20-bit little-endian planar",
		New: func(stream *avcodec.Parameters, _ *avutil.Options) (avcodec.Decoder, error) {
			if stream.Layout.Channels < 1 {
				return nil, audiodec.ErrChannels
			}
			return &lxf{audiodec.NewBase(stream, avutil.SampleS32Planar)}, nil
		},
	})
}

// lxf decodes the samples of Leitch LXF, which have 20 bits.
type lxf struct{ audiodec.Base }

// Decode implements [avcodec.Decoder].
func (d *lxf) Decode(packet *avcodec.Packet, emit func(*avutil.Frame) error) error {
	return d.Run(packet, emit, d.packet)
}

// packet decodes a packet. It contains all samples of the first channel, then all samples of the next one.
//
// Parameters:
//   - data: the packet.
func (d *lxf) packet(data []byte) (used int, err error) {
	pairs := len(data) / (lxfPair * d.Channels())
	if pairs == 0 {
		return 0, audiodec.ErrPacket
	}
	used = pairs * lxfPair * d.Channels()
	for _, out := range audiodec.Planes[int32](d.NewFrame(2 * pairs)) {
		for ; len(out) > 0; out, data = out[2:], data[lxfPair:] {
			first := uint32(data[0])<<12 | uint32(data[1])<<20 | uint32(data[2])<<28
			second := uint32(data[2]&0xf0)<<8 | uint32(data[3])<<16 | uint32(data[4])<<24
			out[0], out[1] = lxfSample(first), lxfSample(second)
		}
	}
	return used, nil
}

// lxfSample writes the high bits of a sample again in its 12 low bits.
//
// Parameters:
//   - v: the sample. Its low bits must be zero.
func lxfSample(v uint32) int32 { return int32(v | v>>20) }
