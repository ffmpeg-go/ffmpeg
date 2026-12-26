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

// Ported to Go from libavcodec/sbcdec.c, libavcodec/sbc.c and libavcodec/sbc_parser.c in FFmpeg 9.1.

package sbc

import (
	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
)

const (
	syncByte    = 0x9C
	speechByte  = 0xAD // The first byte of a frame of mSBC, a variant for speech with constant parameters.
	fixedBytes  = 3    // The number of bytes with the parameters.
	headerBytes = 4    // The parameters and the checksum.
)

// These are the channel modes.
const (
	mono = iota
	dualChannel
	stereo
	jointStereo
)

var sampleRates = [4]int{16000, 32000, 44100, 48000}

// header contains the parameters of a frame.
type header struct {
	rate     int // The index in sampleRates.
	blocks   int
	mode     int
	channels int
	useSNR   bool // The bit allocation does not use the sensitivity of the ear.
	bands    int
	bitpool  int // The number of bits for each block. In the modes mono and dual channel, it is for each channel.
}

// readHeader reads the parameters of a frame. It returns false if they are not correct.
//
// Parameters:
//   - data: the start of the frame.
func readHeader(data []byte) (h header, ok bool) {
	if len(data) < headerBytes {
		return h, false
	}
	if data[0] == speechByte && data[1] == 0 && data[2] == 0 {
		return header{blocks: 15, channels: 1, bands: 8, bitpool: 26}, true
	}
	v := int(data[1])
	h = header{
		rate: v >> 6, blocks: 4 * (v>>4&3 + 1), mode: v >> 2 & 3, channels: 2, useSNR: v&2 != 0, bands: 4 * (v&1 + 1),
		bitpool: int(data[2]),
	}
	if h.mode == mono {
		h.channels = 1
	}
	return h, data[0] == syncByte
}

// isShared tells if the two channels use the same bitpool.
func (h *header) isShared() bool { return h.mode >= stereo }

// maxPool returns the highest correct value of the bitpool.
func (h *header) maxPool() int {
	if h.isShared() {
		return 32 * h.bands
	}
	return 16 * h.bands
}

// size returns the number of bytes in the frame.
func (h *header) size() int {
	bits := h.blocks * h.bitpool
	if h.mode == dualChannel {
		bits *= 2
	}
	if h.mode == jointStereo {
		bits += h.bands
	}
	return headerBytes + h.bands*h.channels/2 + (bits+7)/8
}

// The sensitivity of the ear for each sample rate and band.
var (
	offsets4 = [4][]int{{-1, 0, 0, 0}, {-2, 0, 0, 1}, {-2, 0, 0, 1}, {-2, 0, 0, 1}}
	offsets8 = [4][]int{
		{-2, 0, 0, 0, 0, 0, 0, 1}, {-3, 0, 0, 0, 0, 0, 1, 2}, {-4, 0, 0, 0, 0, 0, 1, 2}, {-4, 0, 0, 0, 0, 0, 1, 2},
	}
)

// allocate returns the number of bits for each band.
//
// Parameters:
//   - scales: the scale factors.
func (h *header) allocate(scales *[2][maxBands]int) (bits [2][maxBands]int) {
	offsets := offsets4[h.rate]
	if h.bands == 8 {
		offsets = offsets8[h.rate]
	}
	// need returns the number of bits that a band needs before the allocation limits them.
	need := func(channel, band int) int {
		scale := scales[channel][band]
		if h.useSNR {
			return scale
		}
		if scale == 0 {
			return -5
		}
		if scale -= offsets[band]; scale > 0 {
			scale /= 2
		}
		return scale
	}
	if !h.isShared() {
		for i := range h.channels {
			var needs [maxBands]int
			for band := range h.bands {
				needs[band] = need(i, band)
			}
			copy(bits[i][:], distribute(needs[:h.bands], h.bitpool))
		}
		return bits
	}
	// The channels share the bits. They alternate for each band.
	var needs [2 * maxBands]int
	for i := range 2 * h.bands {
		needs[i] = need(i&1, i>>1)
	}
	for i, n := range distribute(needs[:2*h.bands], h.bitpool) {
		bits[i&1][i>>1] = n
	}
	return bits
}

// distribute changes the needs of the bands to numbers of bits. A band has no bits, or from 2 to 16 bits. The function decreases
// a level, and each band gets the difference between its need and the level, until there are not sufficient bits.
//
// Parameters:
//   - needs: the needs. The function replaces them with the result.
//   - pool: the number of bits.
func distribute(needs []int, pool int) []int {
	level := 1
	for _, need := range needs {
		level = max(level, need+1)
	}
	used, step := 0, 0
	for {
		level--
		used += step
		step = 0
		for _, need := range needs {
			if need > level+1 && need < level+16 {
				step++
			} else if need == level+1 {
				step += 2
			}
		}
		if used+step >= pool {
			break
		}
	}
	if used+step == pool {
		used += step
		level--
	}
	bits := needs
	var isNext [2 * maxBands]bool // The bands that get bits in the next step.
	for i, need := range needs {
		isNext[i] = need == level+1
		if bits[i] = 0; need >= level+2 {
			bits[i] = min(need-level, 16)
		}
	}
	// The remaining bits go to the first bands.
	for i := 0; i < len(bits) && used < pool; i++ {
		if bits[i] >= 2 && bits[i] < 16 {
			bits[i]++
			used++
		} else if isNext[i] && pool > used+1 {
			bits[i] = 2
			used += 2
		}
	}
	for i := 0; i < len(bits) && used < pool; i++ {
		if bits[i] < 16 {
			bits[i]++
			used++
		}
	}
	return bits
}

func init() {
	avcodec.RegisterParser(&avcodec.ParserDescriptor{
		Name: "sbc", Codecs: []avcodec.ID{"sbc"}, New: func() avcodec.FrameParser { return new(parser) },
	})
}

// parser is the parser for SBC. It finds the end of a frame from the parameters in its first bytes.
type parser struct {
	combiner avcodec.Combiner
	start    [fixedBytes]byte // The first bytes of a frame that is not complete.
	saved    int              // The number of bytes in start.
	buffered int              // The number of bytes that the last call kept.
}

// Parse implements [avcodec.FrameParser].
func (p *parser) Parse(parent *avcodec.Parser, stream *avcodec.Parameters, data []byte) (frame []byte, used int) {
	return p.combiner.Split(parent, data, func(data []byte) int {
		next := -1
		if p.saved > 0 {
			copy(p.start[p.saved:], data)
			next = frameSize(p.start[:], parent, stream) - p.buffered
			p.saved = 0
		} else if next = frameSize(data, parent, stream); next >= len(data) {
			next = -1
		}
		if next < 0 {
			p.saved, p.buffered = copy(p.start[:], data), len(data)
			return avcodec.NotFound
		}
		return next
	})
}

// frameSize returns the size of a frame, or a negative number if its start is not correct. It also writes the properties of the
// frame.
//
// Parameters:
//   - data: the start of the frame.
//   - parent, stream: refer to [avcodec.FrameParser].
func frameSize(data []byte, parent *avcodec.Parser, stream *avcodec.Parameters) int {
	if len(data) < fixedBytes {
		return -1
	}
	h, ok := readHeader([]byte{data[0], data[1], data[2], 0})
	if !ok {
		return -1
	}
	stream.Layout, stream.SampleRate = avutil.ChannelLayout{Channels: h.channels}, sampleRates[h.rate]
	stream.FrameSize = h.blocks * h.bands
	parent.Duration = stream.FrameSize
	return h.size()
}
