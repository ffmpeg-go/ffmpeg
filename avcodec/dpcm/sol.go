// Assorted DPCM codecs
// Copyright (c) 2003 The FFmpeg project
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

// Ported to Go from libavcodec/dpcm.c in FFmpeg 9.1.

package dpcm

import (
	"sync"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiodec"
)

// signSteps contains the differences for the codes of Sol with 16 bits, and of Sierra VMD.
var signSteps = sync.OnceValue(func() *steps {
	return makeSteps(func(code int) int32 { return signed(solSteps3[code&0x7f], code) })
})

func init() {
	audiodec.Register(audiodec.Codec{Name: "sol_dpcm", LongName: "DPCM Sol", New: newSol})
}

// newSol makes a decoder for Sol. The codec tag selects the version of the codec.
//
// Parameters:
//   - stream: the format of the stream.
func newSol(stream *avcodec.Parameters, _ *avutil.Options) (avcodec.Decoder, error) {
	var table *[16]int32
	samples := avutil.SampleU8
	switch stream.Tag {
	case 1:
		table = &solSteps1
	case 2:
		table = &solSteps2
	case 3:
		samples = avutil.SampleS16
	default:
		return nil, audiodec.ErrHeader
	}
	d, err := newDecoder(stream, samples)
	if err != nil {
		return nil, err
	}
	if table == nil {
		d.format, d.steps = &format{}, signSteps()
		return d, nil
	}
	d.last = [2]int32{0x80, 0x80}
	return &sol8{decoder: *d, table: table}, nil
}

// sol8 decodes the versions of Sol with codes of 4 bits and samples of 8 bits.
type sol8 struct {
	decoder
	table *[16]int32
}

// Decode implements [avcodec.Decoder].
func (d *sol8) Decode(packet *avcodec.Packet, emit func(*avutil.Frame) error) error {
	return d.Run(packet, emit, audiodec.Whole(d.packet))
}

// packet decodes a packet. For stereo, each byte has one code for each channel.
//
// Parameters:
//   - data: the packet.
func (d *sol8) packet(data []byte) error {
	channels := d.Channels()
	data = data[:len(data)-len(data)%channels]
	if len(data) == 0 {
		return audiodec.ErrPacket
	}
	out := d.NewFrame(2 * len(data) / channels).Data[0]
	first, second := &d.last[0], &d.last[channels-1]
	for i, code := range data {
		*first = clip8(*first + d.table[code>>4])
		out[2*i] = uint8(*first)
		*second = clip8(*second + d.table[code&15])
		out[2*i+1] = uint8(*second)
	}
	return nil
}

// clip8 limits a sample to 8 bits without a sign.
//
// Parameters:
//   - v: the sample.
func clip8(v int32) int32 { return min(max(v, 0), 255) }
