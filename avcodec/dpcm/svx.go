// Copyright (C) 2008 Jaikrishnan Menon
// Copyright (C) 2011 Stefano Sabatini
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

// Ported to Go from libavcodec/8svx.c in FFmpeg 9.1.

package dpcm

import (
	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiodec"
)

// The differences for the 4-bit codes of 8SVX.
var (
	fibonacciSteps   = [16]int32{-34, -21, -13, -8, -5, -3, -2, -1, 0, 1, 2, 3, 5, 8, 13, 21}
	exponentialSteps = [16]int32{-128, -64, -32, -16, -8, -4, -2, -1, 0, 1, 2, 4, 8, 16, 32, 64}
)

const (
	svxHeader = 2    // The number of bytes before the codes of a channel. The second byte is the first sample.
	svxFrame  = 2048 // The maximum number of bytes for a channel in a frame.
)

func init() {
	audiodec.Register(
		audiodec.Codec{Name: "8svx_fib", LongName: "8SVX fibonacci", New: svxFactory(&fibonacciSteps)},
		audiodec.Codec{Name: "8svx_exp", LongName: "8SVX exponential", New: svxFactory(&exponentialSteps)},
	)
}

// svx decodes 8SVX. The first packet contains all the sound: first the left channel, then the right channel.
type svx struct {
	decoder
	table   *[16]int32
	started bool
	codes   [2][]byte // The codes of each channel that the decoder did not decode yet.
}

// svxFactory returns the function that makes a decoder for 8SVX.
//
// Parameters:
//   - table: the difference for each code.
func svxFactory(table *[16]int32) func(*avcodec.Parameters, *avutil.Options) (avcodec.Decoder, error) {
	return func(stream *avcodec.Parameters, _ *avutil.Options) (avcodec.Decoder, error) {
		d, err := newDecoder(stream, avutil.SampleU8Planar)
		if err != nil {
			return nil, err
		}
		return &svx{decoder: *d, table: table}, nil
	}
}

// Decode implements [avcodec.Decoder]. It ignores the packets after the first one.
func (d *svx) Decode(packet *avcodec.Packet, emit func(*avutil.Frame) error) error {
	if d.started {
		return nil
	}
	return d.Run(packet, emit, d.frame)
}

// Flush implements [avcodec.Decoder]. It has no effect because there is only one packet.
func (d *svx) Flush() {}

// start finds the codes of each channel.
//
// Parameters:
//   - data: the packet.
func (d *svx) start(data []byte) error {
	size := len(data) / d.Channels()
	if size <= svxHeader {
		return audiodec.ErrPacket
	}
	for i := range d.Channels() {
		channel := data[i*size:][:size]
		d.last[i], d.codes[i] = int32(channel[1]^0x80), channel[svxHeader:]
	}
	d.started = true
	return nil
}

// frame decodes a part of the packet.
//
// Parameters:
//   - data: the remaining bytes of the packet. Only their number has an effect after the first call.
func (d *svx) frame(data []byte) (used int, err error) {
	if !d.started {
		if err := d.start(data); err != nil {
			return 0, err
		}
		used = svxHeader * d.Channels()
	}
	count := min(len(d.codes[0]), svxFrame)
	if count == 0 {
		return len(data), nil
	}
	for i, out := range d.NewFrame(2 * count).Data {
		v := d.last[i]
		for j, code := range d.codes[i][:count] {
			v = clip8(v + d.table[code&15])
			out[2*j] = uint8(v)
			v = clip8(v + d.table[code>>4])
			out[2*j+1] = uint8(v)
		}
		d.last[i], d.codes[i] = v, d.codes[i][count:]
	}
	return used + count*d.Channels(), nil
}
