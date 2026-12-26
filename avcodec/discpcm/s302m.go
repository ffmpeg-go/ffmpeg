// SMPTE 302M decoder
// Copyright (c) 2008 Laurent Aimar <fenrir@videolan.org>
// Copyright (c) 2009 Baptiste Coudurier <baptiste.coudurier@gmail.com>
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

// Ported to Go from libavcodec/s302m.c in FFmpeg 9.1.

package discpcm

import (
	"encoding/binary"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiodec"
)

// s302Header is the number of bytes before the samples of an SMPTE 302M packet.
const s302Header = 4

// The values of the option non_pcm_mode. They select the function for packets that contain a compressed stream.
const (
	s302Copy       = iota // Return the data as samples.
	s302Drop              // Ignore the packet.
	s302DecodeCopy        // Decode the stream if possible. If not, return the data as samples.
	s302DecodeDrop        // Decode the stream if possible. If not, the packet is an error.
)

func init() {
	audiodec.Register(audiodec.Codec{
		Name: "s302m", LongName: "SMPTE 302M", ChannelsFromData: true, Options: []string{"non_pcm_mode"},
		New: func(stream *avcodec.Parameters, options *avutil.Options) (avcodec.Decoder, error) {
			mode := options.NamedInt("non_pcm_mode", s302DecodeDrop, s302Copy, s302DecodeDrop, map[string]int{
				"copy": s302Copy, "drop": s302Drop, "decode_copy": s302DecodeCopy, "decode_drop": s302DecodeDrop,
			})
			return &s302{newDecoder(stream), mode}, nil
		},
	})
}

// s302 decodes SMPTE 302M: the samples of AES3 in an MPEG transport stream. The bits of each byte have the opposite order.
type s302 struct {
	decoder
	mode int
}

// Decode implements [avcodec.Decoder].
func (d *s302) Decode(packet *avcodec.Packet, emit func(*avutil.Frame) error) error {
	return d.Run(packet, emit, audiodec.Whole(d.packet))
}

// packet decodes a packet.
//
// Parameters:
//   - data: the packet.
func (d *s302) packet(data []byte) error {
	if len(data) <= s302Header {
		return audiodec.ErrPacket
	}
	header := binary.BigEndian.Uint32(data)
	channels, bits := 2+2*int(header>>14&3), 16+4*int(header>>4&3)
	if s302Header+int(header>>16) != len(data) || bits > 24 {
		return audiodec.ErrPacket
	}
	// The channels are pairs of FL, FR, FC, LFE, BL, BR, DL and DR. Four channels do not have the pair FC and LFE.
	mask := [4]uint64{0x3, 0x33, 0x3f, 0x6000003f}[channels/2-1]
	d.setFormat(avutil.LayoutFromMask(mask), 48000, bits)
	pair := (bits + 4) / 4 // The number of bytes in a pair of samples.
	data = data[s302Header:]
	samples := 2 * (len(data) / pair) / channels
	if samples == 0 {
		return audiodec.ErrPacket
	}
	out := d.NewFrame(samples).Data[0]
	compressed := false
	if bits == 16 {
		samples := avutil.View[int16](out)
		s302Pairs16(samples, data)
		compressed = channels == 2 && s302Compressed(samples, -0x78e, 0x4e1f)
	} else {
		samples := avutil.View[int32](out)
		if bits == 20 {
			s302Pairs20(samples, data)
			compressed = channels == 2 && s302Compressed(samples, 0x6f872000, 0x54e1f000)
		} else {
			s302Pairs24(samples, data)
			compressed = channels == 2 && s302Compressed(samples, -0x69078e00, -0x5ab1e100)
		}
	}
	if compressed && d.mode == s302DecodeDrop {
		return avutil.ErrUnsupported
	}
	if compressed && d.mode == s302Drop {
		d.Discard()
	}
	return nil
}

// reverseBytes changes the order of the bits in each byte.
//
// Parameters:
//   - v: four bytes.
func reverseBytes(v uint32) uint32 { return bits.ReverseBytes32(bits.Reverse32(v)) }

// s302Pairs16 reads pairs of samples with 16 bits. A pair has five bytes. Each sample has four more bits, which are not samples.
//
// Parameters:
//   - out: the output.
//   - data: the pairs.
func s302Pairs16(out []int16, data []byte) {
	for ; len(out) > 0; out, data = out[2:], data[5:] {
		v := reverseBytes(binary.LittleEndian.Uint32(data[1:]))
		out[0], out[1] = int16(uint16(v)<<8|uint16(bits.Reverse8(data[0]))), int16(v>>12)
	}
}

// s302Pairs20 reads pairs of samples with 20 bits. A pair has six bytes. Refer to [s302Pairs16].
func s302Pairs20(out []int32, data []byte) {
	for ; len(out) > 0; out, data = out[2:], data[6:] {
		out[0] = int32(reverseBytes(binary.LittleEndian.Uint32(data)) << 12)
		out[1] = int32(reverseBytes(binary.LittleEndian.Uint32(data[2:])) >> 8 << 12)
	}
}

// s302Pairs24 reads pairs of samples with 24 bits. A pair has seven bytes. Refer to [s302Pairs16].
func s302Pairs24(out []int32, data []byte) {
	for ; len(out) > 0; out, data = out[2:], data[7:] {
		out[0] = int32(reverseBytes(binary.LittleEndian.Uint32(data)) << 8)
		out[1] = int32(reverseBytes(binary.LittleEndian.Uint32(data[3:])) << 4 &^ 0xff)
	}
}

// s302Compressed returns true if the samples are a compressed stream. Such a stream starts with four samples or more with the value
// zero, and then two constant samples.
//
// Parameters:
//   - samples: the samples of two channels.
//   - first, second: the constant samples.
func s302Compressed[T int16 | int32](samples []T, first, second T) bool {
	for i := 0; i < len(samples)-6; i += 2 {
		if samples[i]|samples[i+1]|samples[i+2]|samples[i+3] != 0 {
			return false
		}
		if samples[i+4] == first && samples[i+5] == second {
			return true
		}
	}
	return false
}
