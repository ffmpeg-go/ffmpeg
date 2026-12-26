// LPCM codecs for PCM format found in Blu-ray PCM streams
// Copyright (c) 2009, 2013 Christian Schmidt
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

// Ported to Go from libavcodec/pcm-bluray.c in FFmpeg 9.1.

// Package discpcm decodes samples without compression whose packets have a header: those of Blu-ray, DVD-Video, DVD-Audio,
// SMPTE 302M and Leitch LXF. The header of a packet can change the format of the samples.
package discpcm

import (
	"encoding/binary"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiodec"
)

// blurayHeader is the number of bytes before the samples of a Blu-ray packet.
const blurayHeader = 4

// blurayRates contains the sample rate for each code. Zero is for reserved codes.
var blurayRates = [16]int{1: 48000, 4: 96000, 5: 192000}

// blurayLayouts contains the channels for each code. The order is the position in the output for each channel of the packet.
// Without an order, the positions are the same. A channel after the last one is not in the output.
var blurayLayouts = [16]struct {
	mask  uint64
	order []int
}{
	1: {mask: 0x4}, 3: {mask: 0x3}, 4: {mask: 0x7}, 5: {mask: 0x103}, 6: {mask: 0x107}, 7: {mask: 0x603}, 8: {mask: 0x607},
	9:  {mask: 0x60f, order: []int{0, 1, 2, 4, 5, 3}},
	10: {mask: 0x637, order: []int{0, 1, 2, 5, 3, 4, 6}},
	11: {mask: 0x63f, order: []int{0, 1, 2, 6, 4, 5, 7, 3}},
}

func init() {
	audiodec.Register(audiodec.Codec{
		Name: "pcm_bluray", LongName: "PCM signed 16|20|24-bit big-endian for Blu-ray media", ChannelsFromData: true,
		New: func(stream *avcodec.Parameters, _ *avutil.Options) (avcodec.Decoder, error) {
			return &bluray{newDecoder(stream)}, nil
		},
	})
}

// decoder is the part that the decoders have in common.
type decoder struct{ audiodec.Base }

// newDecoder returns the part that the decoders have in common. The packets set the format of the samples.
//
// Parameters:
//   - stream: the format of the stream.
func newDecoder(stream *avcodec.Parameters) decoder {
	return decoder{audiodec.NewBase(stream, avutil.SampleNone)}
}

// setFormat changes the format of the frames.
//
// Parameters:
//   - layout: the channels.
//   - rate: the sample rate.
//   - bits: the number of bits in a sample. Samples with more than 16 bits are the high bits of 32-bit samples.
func (d *decoder) setFormat(layout avutil.ChannelLayout, rate, bits int) {
	d.Stream.Layout, d.Stream.SampleRate, d.Stream.BitsPerRawSample = layout, rate, bits
	d.Stream.SampleFormat = avutil.SampleS32
	if bits == 16 {
		d.Stream.SampleFormat = avutil.SampleS16
	}
}

// bluray decodes the samples of Blu-ray.
type bluray struct{ decoder }

// Decode implements [avcodec.Decoder].
func (d *bluray) Decode(packet *avcodec.Packet, emit func(*avutil.Frame) error) error {
	return d.Run(packet, emit, d.packet)
}

// packet decodes a packet. The channels alternate. Their number in the packet is always even.
//
// Parameters:
//   - data: the packet.
func (d *bluray) packet(data []byte) (used int, err error) {
	if len(data) < blurayHeader {
		return 0, audiodec.ErrPacket
	}
	bits := 12 + 4*int(data[3]>>6)
	rate, layout := blurayRates[data[2]&15], blurayLayouts[data[2]>>4]
	if (bits != 16 && bits != 24) || rate == 0 || layout.mask == 0 {
		return 0, audiodec.ErrPacket
	}
	d.setFormat(avutil.LayoutFromMask(layout.mask), rate, bits)
	channels := d.Channels()
	size := bits / 8 * (channels + channels&1)
	data = data[blurayHeader:]
	samples := len(data) / size
	if samples == 0 {
		return 0, audiodec.ErrPacket
	}
	data = data[:samples*size]
	order := layout.order
	if order == nil && channels&1 != 0 {
		order = []int{0, 1, 2, 3, 4, 5, 6}[:channels]
	}
	if out := d.NewFrame(samples).Data[0]; bits == 16 {
		big16(avutil.View[int16](out), data, order, size)
	} else {
		big24(avutil.View[int32](out), data, order, size)
	}
	return blurayHeader + len(data), nil
}

// big16 reads samples with 16 bits.
//
// Parameters:
//   - out: the output.
//   - data: the samples.
//   - order: the position in the output for each channel. It is nil if the samples have the same order in the output.
//   - size: the number of bytes for one sample of all channels. It has no effect without an order.
func big16(out []int16, data []byte, order []int, size int) {
	if order == nil {
		data = data[:2*len(out)]
		for i := range out {
			out[i] = int16(binary.BigEndian.Uint16(data[2*i:]))
		}
		return
	}
	for ; len(out) > 0; out, data = out[len(order):], data[size:] {
		for i, position := range order {
			out[position] = int16(binary.BigEndian.Uint16(data[2*i:]))
		}
	}
}

// big24 reads samples with 24 bits. Refer to [big16].
func big24(out []int32, data []byte, order []int, size int) {
	if order == nil {
		for i := range out {
			out[i] = high24(data[3*i:])
		}
		return
	}
	for ; len(out) > 0; out, data = out[len(order):], data[size:] {
		for i, position := range order {
			out[position] = high24(data[3*i:])
		}
	}
}

// high24 reads a sample with 24 bits and returns it as the high bits of a 32-bit sample.
//
// Parameters:
//   - data: the sample.
func high24(data []byte) int32 {
	_ = data[2]
	return int32(uint32(data[0])<<24 | uint32(data[1])<<16 | uint32(data[2])<<8)
}
