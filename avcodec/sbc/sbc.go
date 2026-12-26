// Bluetooth low-complexity, subband codec (SBC)
//
// Copyright (C) 2017  Aurelien Jacobs <aurel@gnuage.org>
// Copyright (C) 2012-2013  Intel Corporation
// Copyright (C) 2008-2010  Nokia Corporation
// Copyright (C) 2004-2010  Marcel Holtmann <marcel@holtmann.org>
// Copyright (C) 2004-2005  Henryk Ploetz <henryk@ploetzli.ch>
// Copyright (C) 2005-2008  Brad Midgley <bmidgley@xmission.com>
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

// Ported to Go from libavcodec/sbcdec.c and libavcodec/sbc.c in FFmpeg 9.1.

// Package sbc contains the decoder and the parser for SBC, the codec that each Bluetooth headset supports.
package sbc

import (
	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/crc"
	"github.com/avsuite-go/ffmpeg/internal/audiodec"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

const (
	maxBands  = 8
	maxBlocks = 16
	extraBits = 2 // The input of the filter has this number of extra bits.
)

func init() {
	audiodec.Register(audiodec.Codec{
		Name: "sbc", LongName: "SBC (low-complexity subband codec)", ChannelsFromData: true, New: newDecoder,
	})
}

// decoder is the decoder for SBC.
type decoder struct {
	audiodec.Base
	scales  [2][maxBands]int
	samples [maxBlocks][2][maxBands]int32
	filters [2]filter
}

// newDecoder creates a decoder.
//
// Parameters:
//   - stream: the format of the stream.
func newDecoder(stream *avcodec.Parameters, _ *avutil.Options) (avcodec.Decoder, error) {
	d := &decoder{Base: audiodec.NewBase(stream, avutil.SampleS16Planar)}
	for i := range d.filters {
		d.filters[i].init()
	}
	return d, nil
}

// Decode implements [avcodec.Decoder].
func (d *decoder) Decode(packet *avcodec.Packet, emit func(*avutil.Frame) error) error {
	return d.Run(packet, emit, d.frame)
}

// frame decodes the first frame of a packet. It returns the size of the frame.
//
// Parameters:
//   - data: the packet.
func (d *decoder) frame(data []byte) (used int, err error) {
	h, ok := readHeader(data)
	if !ok || h.bitpool > h.maxPool() {
		return 0, audiodec.ErrPacket
	}
	r := bitio.NewReader(data)
	r.Skip(headerBytes * 8)
	joint := 0 // The highest bit is for the first band.
	if h.mode == jointStereo {
		joint = int(r.Bits(h.bands)) &^ 1 // The last band cannot be a joint one.
	}
	for i := range h.channels {
		for band := range h.bands {
			d.scales[i][band] = int(r.Bits(4))
		}
	}
	if r.Left() < 0 || data[3] != checksum(data, r.Position()) {
		return 0, audiodec.ErrPacket
	}
	bits := h.allocate(&d.scales)
	if !d.readSamples(&r, &h, &bits) {
		return 0, audiodec.ErrPacket
	}
	for band := range h.bands {
		if joint>>(h.bands-1-band)&1 != 0 {
			for block := range d.samples[:h.blocks] {
				s := &d.samples[block]
				s[0][band], s[1][band] = s[0][band]+s[1][band], s[0][band]-s[1][band]
			}
		}
	}
	d.Stream.Layout = avutil.ChannelLayout{Channels: h.channels}
	for i, out := range audiodec.Planes[int16](d.NewFrame(h.blocks * h.bands)) {
		for block := range h.blocks {
			d.filters[i].synthesize(out[block*h.bands:][:h.bands], d.samples[block][i][:h.bands])
		}
	}
	return (r.Position() + 7) / 8, nil
}

// readSamples reads the samples of the bands. It returns false if the packet is too short.
//
// Parameters:
//   - r: the packet.
//   - h: the header.
//   - bits: the number of bits for each band.
func (d *decoder) readSamples(r *bitio.Reader, h *header, bits *[2][maxBands]int) bool {
	total := 0
	for i := range h.channels {
		for _, n := range bits[i][:h.bands] {
			total += n * h.blocks
		}
	}
	if total > r.Left()+1 { // FFmpeg permits one bit more than the packet has.
		return false
	}
	for block := range h.blocks {
		for i := range h.channels {
			for band, n := range bits[i][:h.bands] {
				if n == 0 {
					d.samples[block][i][band] = 0
					continue
				}
				shift := d.scales[i][band] + 1 + extraBits
				v := (uint64(r.Bits(n))<<1 | 1) << shift / uint64(1<<n-1)
				d.samples[block][i][band] = int32(v) - 1<<shift
			}
		}
	}
	return true
}

// table is for the checksum of the header.
var table = crc.New(8, 0x1D)

// checksum returns the checksum of a frame. The checksum does not include the first byte and the checksum itself.
//
// Parameters:
//   - data: the packet.
//   - size: the number of bits before the samples.
func checksum(data []byte, size int) byte {
	sum := table.Update(0x0F, data[1:3])
	sum = table.Update(sum, data[headerBytes:size/8])
	if size&7 != 0 { // Only the high half of the last byte is in the checksum.
		sum ^= uint32(data[size/8] & 0xF0)
		for range 4 {
			if sum <<= 1; sum&0x100 != 0 {
				sum ^= 0x11D
			}
		}
	}
	return byte(sum)
}
