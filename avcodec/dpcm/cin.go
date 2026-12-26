// Delphine Software International CIN audio decoder
// Copyright (c) 2006 Gregory Montoir (cyx@users.sourceforge.net)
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

// Ported to Go from libavcodec/dsicinaudio.c in FFmpeg 9.1.

package dpcm

import (
	"encoding/binary"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiodec"
)

func init() {
	audiodec.Register(audiodec.Codec{
		Name: "dsicinaudio", LongName: "Delphine Software International CIN audio", ChannelsFromData: true, New: newCin,
	})
}

// cin decodes Delphine CIN. The stream has one channel, and only its first packet starts with a sample.
type cin struct {
	decoder
	started bool
}

// newCin makes a decoder for Delphine CIN.
//
// Parameters:
//   - stream: the format of the stream.
func newCin(stream *avcodec.Parameters, _ *avutil.Options) (avcodec.Decoder, error) {
	d := &cin{decoder: decoder{Base: audiodec.NewBase(stream, avutil.SampleS16), steps: (*steps)(&cinSteps)}}
	d.Stream.Layout = avutil.DefaultLayout(1)
	if d.Stream.SampleRate == 0 {
		d.Stream.SampleRate = 8000
	}
	return d, nil
}

// Decode implements [avcodec.Decoder].
func (d *cin) Decode(packet *avcodec.Packet, emit func(*avutil.Frame) error) error {
	return d.Run(packet, emit, audiodec.Whole(d.packet))
}

// Flush implements [avcodec.Decoder]. The packets after it continue from the last sample, because they contain no sample.
func (d *cin) Flush() {}

// packet decodes a packet.
//
// Parameters:
//   - data: the packet.
func (d *cin) packet(data []byte) error {
	if d.started {
		d.steps.add(avutil.View[int16](d.NewFrame(len(data)).Data[0]), data, &d.last, 1)
		return nil
	}
	if len(data) < 2 {
		return audiodec.ErrPacket
	}
	d.started = true
	out := avutil.View[int16](d.NewFrame(len(data) - 1).Data[0])
	out[0] = int16(binary.LittleEndian.Uint16(data))
	d.last[0] = int32(out[0])
	d.steps.add(out[1:], data[2:], &d.last, 1)
	return nil
}
