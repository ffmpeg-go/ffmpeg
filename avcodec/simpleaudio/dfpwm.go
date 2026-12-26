// DFPWM decoder
// Copyright (c) 2022 Jack Bruienne
// Copyright (c) 2012, 2016 Ben "GreaseMonkey" Russell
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

// Ported to Go from libavcodec/dfpwmdec.c in FFmpeg 9.1.

package simpleaudio

import (
	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiodec"
)

func init() {
	audiodec.Register(audiodec.Codec{Name: "dfpwm", LongName: "DFPWM1a audio", New: newDFPWM})
}

// dfpwm decodes DFPWM1a, which has one bit for each sample. Each bit moves a charge to one of the two ends of its range. The
// strength of the move increases while the bits are equal.
type dfpwm struct {
	decoder
	charge, strength, filtered, target int32
}

// newDFPWM makes a decoder for DFPWM1a.
//
// Parameters:
//   - stream: the format of the stream.
func newDFPWM(stream *avcodec.Parameters, _ *avutil.Options) (avcodec.Decoder, error) {
	d := &dfpwm{decoder: newDecoder(stream, avutil.SampleU8), target: -128}
	d.Stream.BitsPerRawSample = 8
	d.decode = audiodec.Whole(d.packet)
	return d, nil
}

// packet decodes a packet. The channels alternate, but they share one state.
//
// Parameters:
//   - data: the packet.
func (d *dfpwm) packet(data []byte) error {
	if 8*len(data)%d.Channels() != 0 {
		return avutil.ErrUnsupported
	}
	out := d.NewFrame(8 * len(data) / d.Channels()).Data[0]
	for i, bits := range data {
		for j := range 8 {
			out[8*i+j] = d.sample(bits >> j & 1)
		}
	}
	return nil
}

// sample decodes one bit.
//
// Parameters:
//   - bit: the bit.
func (d *dfpwm) sample(bit byte) uint8 {
	target := int32(bit)*255 - 128
	old := d.charge
	d.charge += (d.strength*(target-d.charge) + 512) >> 10
	if d.charge == old && d.charge != target {
		d.charge += int32(bit)*2 - 1
	}
	v := d.charge
	if target == d.target {
		d.strength = min(d.strength+1, 1023)
	} else {
		d.strength--
		v = (v + old + 1) >> 1 // The mean value decreases the noise when the direction changes.
	}
	d.strength = max(d.strength, 8)
	d.target = target
	d.filtered += (140*(v-d.filtered) + 128) >> 8 // This is a low-pass filter.
	return uint8(d.filtered + 128)
}
