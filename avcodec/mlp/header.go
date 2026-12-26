// MLP and TrueHD common functions
// Copyright (c) 2007-2008 Ian Caulfield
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

// Ported to Go from libavcodec/mlp.c, libavcodec/mlp_parse.c and libavcodec/mlp_parse.h in FFmpeg 9.1.

package mlp

import (
	"encoding/binary"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/crc"
	"github.com/avsuite-go/ffmpeg/internal/audiodec"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// syncWord is the start of a major header. The last byte is the type of the stream.
const syncWord = 0xf8726f00

// These are the types of a stream.
const (
	typeTrueHD = 0xba
	typeMLP    = 0xbb
)

// headerSize is the size of a major header without its extension.
const headerSize = 28

// headerCheck is the check at the end of a major header.
var headerCheck = crc.New(16, 0x2D)

// These are the masks of some channel layouts.
const (
	maskMono         = 0x4
	maskStereo       = 0x3
	mask2F1R         = 0x103
	mask3F           = 0x7
	mask3F1R         = 0x107
	maskQuad         = 0x33
	mask5Back        = 0x37
	mask5Point1Back  = 0x3F
	maskLowFrequency = 0x8
	maskSide         = 0x600 // The left and the right side.
)

// mlpMasks gives the loudspeakers for each code of an MLP stream.
var mlpMasks = [32]uint64{
	maskMono, maskStereo, mask2F1R, maskQuad, maskStereo | maskLowFrequency, mask2F1R | maskLowFrequency,
	maskQuad | maskLowFrequency, mask3F, mask3F1R, mask5Back, mask3F | maskLowFrequency, mask3F1R | maskLowFrequency, mask5Point1Back,
	mask3F1R, mask5Back, mask3F | maskLowFrequency, mask3F1R | maskLowFrequency, mask5Point1Back, maskQuad | maskLowFrequency,
	mask5Back, mask5Point1Back,
}

// channelGroups gives the loudspeakers for each bit in the header of a TrueHD stream. This is also the order of the channels.
var channelGroups = [13][]avutil.Channel{{0, 1}, {2}, {3}, {9, 10}, {12, 14}, {6, 7}, {4, 5}, {8}, {11}, {33, 34}, {31, 32}, {13}, {35}}

// trueHDMask converts the loudspeakers from the header of a TrueHD stream to a mask.
//
// Parameters:
//   - groups: one bit for each entry of channelGroups.
func trueHDMask(groups uint32) (mask uint64) {
	for i, group := range channelGroups {
		if groups>>i&1 != 0 {
			for _, c := range group {
				mask |= 1 << c
			}
		}
	}
	return mask
}

// trueHDChannel returns the position of a channel in the output. The result is -1 if the layout does not have the channel.
//
// Parameters:
//   - mask: the channel layout.
//   - index: the position in the order of the stream.
func trueHDChannel(mask uint64, index int) int {
	for _, group := range channelGroups {
		for _, c := range group {
			if mask>>c&1 == 0 {
				continue
			}
			if index == 0 {
				return bits.OnesCount64(mask & (1<<c - 1))
			}
			index--
		}
	}
	return -1
}

// modifier tells more about the channels of a substream.
type modifier uint8

// These are the values of the type modifier. The first two are for two channels, and the last one is for more channels.
const (
	modifierMatrix     modifier = 1 // The surround channels are in the two channels.
	modifierHeadphones modifier = 2
	modifierBack       modifier = 2 // The back channel is in the surround channels.
)

// header is a major header. It has the format of the stream.
type header struct {
	streamType  uint8
	size        int // The number of bytes.
	sampleBits  [2]int
	sampleRates [2]int
	arrangement int // The code of the channel layout.
	modifiers   [3]modifier
	mask        uint64    // The channel layout of an MLP stream.
	masks       [2]uint64 // The layouts of the second and the third substream of a TrueHD stream.
	unitSize    int       // The number of samples in an access unit.
	noiseSize   int       // The number of samples after which the noise repeats.
	isVariable  bool      // The bit rate is not constant.
	peakRate    int64     // The largest bit rate.

	substreams    int
	substreamInfo uint8 // The substreams for each number of channels.
}

// sampleRate returns the sample rate for a code. The result is zero for an incorrect code.
//
// Parameters:
//   - code: the code.
func sampleRate(code uint32) int {
	switch {
	case code == 0xF:
		return 0
	case code&8 != 0:
		return 44100 << (code & 7)
	default:
		return 48000 << (code & 7)
	}
}

// parseHeader reads a major header.
//
// Parameters:
//   - data: the data after the first 4 bytes of an access unit.
func parseHeader(data []byte) (*header, error) {
	if len(data) < headerSize {
		return nil, audiodec.ErrPacket
	}
	h := &header{size: headerSize}
	if binary.BigEndian.Uint32(data) == syncWord|typeTrueHD && data[25]&1 != 0 {
		h.size += 2 + int(data[26]>>4)*2
	}
	if len(data) < h.size || headerSum(data[:h.size]) != 0 {
		return nil, audiodec.ErrPacket
	}
	r := bitio.NewReader(data)
	if r.Bits(24) != syncWord>>8 {
		return nil, audiodec.ErrPacket
	}
	h.streamType = uint8(r.Bits(8))
	var rateCode uint32
	switch h.streamType {
	case typeMLP:
		sizes := [16]int{16, 20, 24}
		h.sampleBits[0], h.sampleBits[1] = sizes[r.Bits(4)], sizes[r.Bits(4)]
		rateCode = r.Bits(4)
		h.sampleRates[1] = sampleRate(r.Bits(4))
		r.Skip(11)
		h.arrangement = int(r.Bits(5))
		h.mask = mlpMasks[h.arrangement]
	case typeTrueHD:
		h.sampleBits[0] = 24
		rateCode = r.Bits(4)
		r.Skip(4)
		h.modifiers[0], h.modifiers[1] = modifier(r.Bits(2)), modifier(r.Bits(2))
		h.arrangement = int(r.Bits(5))
		h.masks[0] = trueHDMask(uint32(h.arrangement))
		h.modifiers[2] = modifier(r.Bits(2))
		h.masks[1] = trueHDMask(r.Bits(13))
	default:
		return nil, audiodec.ErrPacket
	}
	h.sampleRates[0] = sampleRate(rateCode)
	h.unitSize, h.noiseSize = 40<<(rateCode&7), 64<<(rateCode&7)
	r.Skip(48)
	h.isVariable = r.Flag()
	h.peakRate = (int64(r.Bits(15))*int64(h.sampleRates[0]) + 8) >> 4
	h.substreams = int(r.Bits(4))
	r.Skip(4)
	h.substreamInfo = uint8(r.Bits(8))
	return h, nil
}

// headerSum returns the difference between the check in a major header and the correct one.
//
// Parameters:
//   - data: the header.
func headerSum(data []byte) uint16 {
	end := len(data) - 4
	sum := uint16(headerCheck.Update(0, data[:end]))
	return sum ^ binary.BigEndian.Uint16(data[end:]) ^ binary.BigEndian.Uint16(data[end+2:])
}

// parity returns the parity of the headers of an access unit. The result is 0xF if it is correct.
//
// Parameters:
//   - parts: the first 4 bytes and the headers of the substreams.
func parity(parts ...[]byte) byte {
	var sum byte
	for _, part := range parts {
		for _, b := range part {
			sum ^= b
		}
	}
	return (sum>>4 ^ sum) & 0xF
}
