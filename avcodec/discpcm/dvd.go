// LPCM codecs for PCM formats found in Video DVD streams
// Copyright (c) 2013 Christian Schmidt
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

// Ported to Go from libavcodec/pcm-dvd.c in FFmpeg 9.1.

package discpcm

import (
	"encoding/binary"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiodec"
)

// dvdHeader is the number of bytes before the samples of a DVD-Video packet.
const dvdHeader = 3

func init() {
	audiodec.Register(audiodec.Codec{
		Name: "pcm_dvd", LongName: "PCM signed 16|20|24-bit big-endian for DVD-Video media", ChannelsFromData: true,
		New: func(stream *avcodec.Parameters, _ *avutil.Options) (avcodec.Decoder, error) {
			return &dvd{decoder: newDecoder(stream)}, nil
		},
	})
}

// dvd decodes the samples of DVD-Video.
type dvd struct {
	decoder
	header [dvdHeader]byte // The part of the last header that contains the format.
	bits   int             // The number of bits in a sample. Zero if there is no format.
	block  int             // The number of bytes that contain a number of full samples for all channels.
	rest   []byte          // The start of a block that continues in the next packet.
}

// Decode implements [avcodec.Decoder].
func (d *dvd) Decode(packet *avcodec.Packet, emit func(*avutil.Frame) error) error {
	return d.Run(packet, emit, audiodec.Whole(d.packet))
}

// setHeader reads the header of a packet. If the format changes, the decoder removes the rest of the last packet.
//
// Parameters:
//   - data: the packet.
func (d *dvd) setHeader(data []byte) error {
	header := [dvdHeader]byte{data[0] & 0xe0, data[1], data[2]} // The other bits are the number of the frame.
	if d.bits != 0 && d.header == header {
		return nil
	}
	d.rest, d.bits = d.rest[:0], 0
	bits, channels := 16+4*int(header[1]>>6), 1+int(header[1]&7)
	if bits > 24 {
		return avutil.ErrInvalidData
	}
	d.setFormat(avutil.DefaultLayout(channels), [4]int{48000, 96000, 44100, 32000}[header[1]>>4&3], bits)
	switch {
	case bits == 16:
		d.block = 2 * channels
	case 4%channels == 0:
		d.block = bits / 2 // Four samples are a group: first the high 16 bits of each sample, then the low bits.
	case channels == 8:
		d.block = 2 * bits / 2
	default:
		d.block = channels * bits / 2
	}
	d.header, d.bits = header, bits
	return nil
}

// packet decodes a packet.
//
// Parameters:
//   - data: the packet.
func (d *dvd) packet(data []byte) error {
	if len(data) < dvdHeader {
		return audiodec.ErrPacket
	}
	if err := d.setHeader(data); err != nil {
		return err
	}
	data = data[dvdHeader:]
	if len(d.rest) > 0 {
		data = append(d.rest, data...)
	}
	size := len(data) / d.block * d.block
	if size == 0 {
		return audiodec.ErrPacket
	}
	out := d.NewFrame(size * 8 / d.bits / d.Channels()).Data[0]
	if d.bits == 16 {
		big16(avutil.View[int16](out), data, nil, 0)
	} else {
		group := 4
		if d.Channels() == 1 {
			group = 2
		}
		dvdGroups(avutil.View[int32](out), data, group, d.bits)
	}
	d.rest = append(d.rest[:0], data[size:]...)
	return nil
}

// dvdGroups reads groups of samples with 20 or 24 bits.
//
// Parameters:
//   - out: the output.
//   - data: the groups.
//   - group: the number of samples in a group.
//   - bits: the number of bits in a sample.
func dvdGroups(out []int32, data []byte, group, bits int) {
	size := group * bits / 8
	for ; len(out) > 0; out, data = out[group:], data[size:] {
		low := data[2*group : size]
		for i := range out[:group] {
			v := uint32(binary.BigEndian.Uint16(data[2*i:])) << 16
			switch {
			case bits == 24:
				v |= uint32(low[i]) << 8
			case i&1 == 0:
				v |= uint32(low[i/2]&0xf0) << 8
			default:
				v |= uint32(low[i/2]&0x0f) << 12
			}
			out[i] = int32(v)
		}
	}
}
