// Direct Stream Digital (DSD) decoder
// Copyright (c) 2014 Peter Ross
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

// Ported to Go from libavcodec/dsddec.c in FFmpeg 9.1.

// Package dsd contains the decoders for Direct Stream Digital audio, the format of the Super Audio CD. The result is PCM with one
// sample for each byte.
package dsd

import (
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiodec"
	"github.com/avsuite-go/ffmpeg/internal/dsd"
)

func init() {
	for _, f := range []format{
		{"dsd_lsbf", "least significant bit first", true, false},
		{"dsd_msbf", "most significant bit first", false, false},
		{"dsd_msbf_planar", "most significant bit first, planar", false, true},
		{"dsd_lsbf_planar", "least significant bit first, planar", true, true},
	} {
		audiodec.Register(audiodec.Codec{
			Name: f.name, LongName: "DSD (Direct Stream Digital), " + f.order,
			New: func(stream *avcodec.Parameters, _ *avutil.Options) (avcodec.Decoder, error) {
				if stream.Layout.Channels <= 0 {
					return nil, audiodec.ErrChannels
				}
				d := &decoder{Base: audiodec.NewBase(stream, avutil.SampleFloatPlanar), format: f}
				d.converters = make([]dsd.Converter, d.Channels())
				return d, nil
			},
		})
	}
}

// format describes the order of the bits and bytes.
type format struct {
	name     string
	order    string
	isLittle bool // The first bit is the least significant one.
	isPlanar bool // The bytes of a channel come one after the other.
}

// decoder converts packets to frames.
type decoder struct {
	audiodec.Base
	format
	converters []dsd.Converter
	channel    []byte // The bytes of one channel.
}

// Decode makes a frame from one packet.
func (d *decoder) Decode(packet *avcodec.Packet, emit func(*avutil.Frame) error) error {
	return d.Run(packet, emit, d.decodePacket)
}

// decodePacket converts the bytes of all channels.
//
// Parameters:
//   - data: the packet.
func (d *decoder) decodePacket(data []byte) (used int, err error) {
	channels := d.Channels()
	samples := len(data) / channels
	if samples == 0 {
		return 0, audiodec.ErrPacket
	}
	for ch, dst := range audiodec.Planes[float32](d.NewFrame(samples)) {
		d.channel = d.channel[:0]
		if d.isPlanar {
			d.channel = append(d.channel, data[ch*samples:][:samples]...)
		} else {
			for i := range samples {
				d.channel = append(d.channel, data[i*channels+ch])
			}
		}
		if d.isLittle {
			for i, b := range d.channel {
				d.channel[i] = bits.Reverse8(b)
			}
		}
		d.converters[ch].Convert(dst, d.channel)
	}
	return samples * channels, nil
}
