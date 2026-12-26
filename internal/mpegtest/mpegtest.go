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

// Package mpegtest makes MPEG audio for tests, because FFmpeg has no encoder for some of the layers.
package mpegtest

import (
	"encoding/binary"
	"math/rand/v2"
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec/mpeg4audio"
	"github.com/avsuite-go/ffmpeg/avcodec/mpegaudio"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// These are the parts after the header of a frame of layer 1 or 2, in bytes.
const (
	checksumSize   = 2
	allocationSize = 32 // The largest size.
)

// Stream describes a stream with random audio.
type Stream struct {
	Name    string
	Layer   int
	Rate    int // The index of the sample rate.
	BitRate int // The code of the bit rate.
	Mode    mpegaudio.ChannelMode
	Seed    int // Different numbers give different audio.
}

// Streams has all layers, all versions of MPEG and all channel modes.
var Streams = []Stream{
	{"layer 1", 1, 0, 12, mpegaudio.Stereo, 0},
	{"layer 1 joint", 1, 4, 9, mpegaudio.JointStereo, 0},
	{"layer 2", 2, 1, 10, mpegaudio.DualChannel, 0},
	{"layer 2 joint", 2, 0, 8, mpegaudio.JointStereo, 0},
	{"layer 2 low rate", 2, 3, 6, mpegaudio.Mono, 0},
	{"layer 3", 3, 0, 9, mpegaudio.Stereo, 0},
	{"layer 3 joint", 3, 2, 11, mpegaudio.JointStereo, 0},
	{"layer 3 low rate", 3, 4, 8, mpegaudio.JointStereo, 0},
	{"layer 3 lowest rate", 3, 8, 4, mpegaudio.Mono, 0},
}

// Frames makes frames with random audio.
//
// Parameters:
//   - count: the number of frames.
func (s Stream) Frames(count int) (frames [][]byte) {
	r := rand.New(rand.NewPCG(uint64(s.Layer), uint64(s.Rate+s.Seed<<8)))
	for range count {
		h := mpegaudio.Header{
			Layer: s.Layer, RateIndex: s.Rate, BitRateIndex: s.BitRate, Mode: s.Mode, LowRate: s.Rate > 2,
			Padding: r.IntN(2) > 0,
		}
		if s.Mode == mpegaudio.JointStereo {
			h.ModeExtension = r.IntN(4)
		}
		h, _ = mpegaudio.ParseHeader(h.Encode())
		data := make([]byte, h.FrameSize)
		for i := range data {
			data[i] = byte(r.Uint32())
		}
		binary.BigEndian.PutUint32(data, h.Encode())
		if s.Layer < 3 {
			// Most bits of the allocation are zero, so that the samples need fewer bits than the frame has.
			for i := range allocationSize {
				data[mpegaudio.HeaderSize+checksumSize+i] &= byte(r.Uint32() & r.Uint32() & r.Uint32())
			}
		} else {
			copy(data[mpegaudio.HeaderSize:], sideInformation(r, &h))
		}
		frames = append(frames, data)
	}
	return frames
}

// groups lists the number of channels of each frame in a packet of MP3 in MPEG-4, for each channel configuration.
var groups = [8][]int{1: {1}, 2: {2}, 3: {1, 2}, 4: {1, 2, 1}, 5: {1, 2, 2}, 6: {1, 2, 2, 1}, 7: {1, 2, 2, 2, 1}}

// Multichannel makes packets of MP3 in MPEG-4 with random audio. The result also has the configuration of the stream.
//
// Parameters:
//   - config: the channel configuration of MPEG-4, from 1 to 7.
//   - count: the number of packets.
func (s Stream) Multichannel(config, count int) (extradata []byte, packets [][]byte) {
	packets = make([][]byte, count)
	rate := 0
	for group, channels := range groups[config] {
		part := s
		part.Seed = group
		if part.Mode = mpegaudio.JointStereo; channels == 1 {
			part.Mode = mpegaudio.Mono
		}
		for i, frame := range part.Frames(count) {
			// The size of the frame replaces the synchronization code.
			header := binary.BigEndian.Uint32(frame)
			binary.BigEndian.PutUint32(frame, uint32(len(frame))<<20|header&0xfffff)
			h, _ := mpegaudio.ParseHeader(header)
			rate = h.SampleRate
			packets[i] = append(packets[i], frame...)
		}
	}
	w := bitio.NewWriter(nil)
	w.Bits(5, 31) // The next number is the codec less 32.
	w.Bits(6, uint32(mpeg4audio.Layer3-32))
	w.Bits(4, uint32(slices.Index(mpeg4audio.SampleRates[:], rate)))
	w.Bits(4, uint32(config))
	return w.Bytes(), packets
}

// sideInformation makes correct parameters for the granules of a frame. The frame does not use data of the frames before it.
//
// Parameters:
//   - r: the source of random numbers.
//   - h: the header of the frame.
func sideInformation(r *rand.Rand, h *mpegaudio.Header) []byte {
	w := bitio.NewWriter(nil)
	granules, size := 2, 32
	scaleBits := 4
	if h.LowRate {
		granules, size, scaleBits = 1, 17, 9
		w.Bits(8, 0)
		w.Bits(h.Channels, 0)
	} else {
		w.Bits(9, 0)
		w.Bits(7-2*h.Channels, 0)
		w.Bits(4*h.Channels, r.Uint32N(1<<(4*h.Channels)))
	}
	if h.Channels == 1 {
		size = size/2 + 1
	}
	part := 8 * (h.FrameSize - mpegaudio.HeaderSize - size) / (granules * h.Channels)
	for range granules * h.Channels {
		w.Bits(12, uint32(min(part, 1<<12-1)))
		w.Bits(9, r.Uint32N(200))
		w.Bits(8, 150+r.Uint32N(50))
		w.Bits(scaleBits, r.Uint32N(1<<scaleBits))
		short := r.IntN(2) > 0
		w.Flag(short)
		// The tables, the gains and the regions can have all values.
		if short {
			w.Bits(2, 1+r.Uint32N(3))
			w.Bits(20, r.Uint32N(1<<20))
		} else {
			w.Bits(22, r.Uint32N(1<<22))
		}
		if !h.LowRate {
			w.Bits(1, r.Uint32N(2))
		}
		w.Bits(2, r.Uint32N(4))
	}
	return w.Bytes()
}
