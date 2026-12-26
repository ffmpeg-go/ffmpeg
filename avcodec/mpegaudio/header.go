// MPEG Audio header decoder
// Copyright (c) 2001, 2002 Fabrice Bellard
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

// Ported to Go from libavcodec/mpegaudiodecheader.c, libavcodec/mpegaudiotabs.h and libavcodec/mpegaudio.c in FFmpeg 9.1.

// Package mpegaudio decodes and encodes MPEG audio: MP1, MP2 and MP3.
package mpegaudio

import (
	"errors"
	"fmt"
	"math"
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// These are the codecs of the package.
const (
	MP1    avcodec.ID = "mp1"
	MP2    avcodec.ID = "mp2"
	MP3    avcodec.ID = "mp3"
	MP3ADU avcodec.ID = "mp3adu" // MP3 in application data units: each packet has all its data.
	MP3On4 avcodec.ID = "mp3on4" // MP3 in MPEG-4, with up to 8 channels.
)

// HeaderSize is the number of bytes in the header of a frame.
const HeaderSize = 4

const (
	maxChannels       = 2
	maxFrameSize      = 1152 // In samples.
	MaxCodedFrameSize = 1792 // In bytes.
	bands             = 32   // The number of frequency bands.
)

// ChannelMode is the relation between the channels.
type ChannelMode uint8

const (
	Stereo ChannelMode = iota
	JointStereo
	DualChannel
	Mono
)

// These bits of the field ModeExtension of a header are for joint stereo in layer 3.
const (
	intensityStereo = 1
	MidSideStereo   = 2
)

// Header is the header of a frame.
type Header struct {
	FrameSize     int  // The number of bytes in the frame, or zero if the header does not contain it (free format).
	Layer         int  // From 1 to 3.
	Protected     bool // A checksum comes after the header.
	SampleRate    int
	RateIndex     int // From 0 to 8.
	BitRate       int // In bits for each second, or zero.
	BitRateIndex  int // The code of the bit rate.
	Channels      int
	Mode          ChannelMode
	ModeExtension int
	LowRate       bool // The sample rate is from MPEG-2 or MPEG-2.5.
	Padding       bool
	Private       bool
	Copyright     bool
	Original      bool
	Emphasis      int
}

// bitRates contains the bit rates in kbit/s. The indexes are the low sample rates, the layer minus 1, and the code.
var bitRates = [2][3][15]uint16{
	{
		{0, 32, 64, 96, 128, 160, 192, 224, 256, 288, 320, 352, 384, 416, 448},
		{0, 32, 48, 56, 64, 80, 96, 112, 128, 160, 192, 224, 256, 320, 384},
		{0, 32, 40, 48, 56, 64, 80, 96, 112, 128, 160, 192, 224, 256, 320},
	},
	{
		{0, 32, 48, 56, 64, 80, 96, 112, 128, 144, 160, 176, 192, 224, 256},
		{0, 8, 16, 24, 32, 40, 48, 56, 64, 80, 96, 112, 128, 144, 160},
		{0, 8, 16, 24, 32, 40, 48, 56, 64, 80, 96, 112, 128, 144, 160},
	},
}

// sampleRates contains the sample rates of MPEG-1. The other versions use one half and one quarter of them.
var sampleRates = [3]int{44100, 48000, 32000}

// CheckHeader tells if the bytes can be a header.
//
// Parameters:
//   - header: the bytes. The first one is the highest one.
func CheckHeader(header uint32) bool {
	return header&0xffe00000 == 0xffe00000 && // The synchronization code.
		header&(3<<19) != 1<<19 && // The version.
		header&(3<<17) != 0 && // The layer.
		header&(0xf<<12) != 0xf<<12 && // The bit rate.
		header&(3<<10) != 3<<10 // The sample rate.
}

// errNoHeader is a variable because a search for the first frame can get this error for each byte of a file.
var errNoHeader = fmt.Errorf("no header of an MPEG audio frame: %w", avutil.ErrInvalidData)

// ParseHeader reads the header of a frame.
//
// Parameters:
//   - header: refer to [CheckHeader].
func ParseHeader(header uint32) (h Header, err error) {
	if !CheckHeader(header) {
		return h, errNoHeader
	}
	flag := func(bit int) bool { return header>>bit&1 != 0 }
	divider := 0 // The sample rate is divided by 1, 2 or 4.
	if !flag(20) {
		divider = 2
	} else if !flag(19) {
		divider = 1
	}
	h = Header{
		Layer: 4 - int(header>>17&3), Protected: !flag(16), LowRate: divider > 0,
		BitRateIndex: int(header >> 12 & 0xf), Padding: flag(9), Private: flag(8),
		Mode: ChannelMode(header >> 6 & 3), ModeExtension: int(header >> 4 & 3),
		Copyright: flag(3), Original: flag(2), Emphasis: int(header & 3), Channels: 2,
	}
	rate := int(header >> 10 & 3)
	h.RateIndex, h.SampleRate = rate+3*divider, sampleRates[rate]>>divider
	if h.Mode == Mono {
		h.Channels = 1
	}
	if h.BitRateIndex == 0 {
		return h, nil
	}
	padding, low := int(header>>9&1), 0
	if h.LowRate {
		low = 1
	}
	kilobits := int(bitRates[low][h.Layer-1][h.BitRateIndex])
	h.BitRate = kilobits * 1000
	switch h.Layer {
	case 1:
		h.FrameSize = (kilobits*12000/h.SampleRate + padding) * 4
	case 2:
		h.FrameSize = kilobits*144000/h.SampleRate + padding
	default:
		h.FrameSize = kilobits*144000/(h.SampleRate<<low) + padding
	}
	return h, nil
}

// Encode returns the bytes of the header.
func (h *Header) Encode() uint32 {
	version := 0
	if h.RateIndex < 6 {
		version = 3 - h.RateIndex/3
	}
	v := uint32(0xffe)<<20 | uint32(version)<<19 | uint32(4-h.Layer)<<17 | uint32(h.BitRateIndex)<<12 |
		uint32(h.RateIndex%3)<<10 | uint32(h.Mode)<<6 | uint32(h.ModeExtension)<<4 | uint32(h.Emphasis)
	for bit, set := range map[int]bool{16: !h.Protected, 9: h.Padding, 8: h.Private, 3: h.Copyright, 2: h.Original} {
		if set {
			v |= 1 << bit
		}
	}
	return v
}

// ID returns the codec of the frame.
func (h *Header) ID() avcodec.ID { return [...]avcodec.ID{MP1, MP2, MP3}[h.Layer-1] }

// Samples returns the number of samples of each channel in the frame.
func (h *Header) Samples() int {
	switch {
	case h.Layer == 1:
		return 384
	case h.Layer == 3 && h.LowRate:
		return 576
	}
	return maxFrameSize
}

// allocations returns the table for the bit allocation of layer 2. Each element is for one band.
//
// Parameters:
//   - bitRate: the bit rate of all channels in kbit/s.
//   - channels: the number of channels.
//   - rate: the sample rate.
//   - low: true for the sample rates of MPEG-2.
func allocations(bitRate, channels, rate int, low bool) [][]uint8 {
	each := bitRate / channels
	switch {
	case low:
		return allocation4
	case rate == 48000 && each >= 56, each >= 56 && each <= 80:
		return allocation1[:27]
	case rate != 48000 && each >= 96:
		return allocation1
	case rate != 32000 && each <= 48:
		return allocation3[:8]
	}
	return allocation3
}

// LastBitRate is the code of the highest bit rate.
const LastBitRate = 14

// BitRates returns the bit rates of layer 3 in kbit/s. The index is the code of the bit rate.
//
// Parameters:
//   - low: true for the sample rates of MPEG-2 and MPEG-2.5.
func BitRates(low bool) (rates [LastBitRate + 1]int) {
	version := 0
	if low {
		version = 1
	}
	for i, rate := range bitRates[version][2] {
		rates[i] = int(rate)
	}
	return rates
}

// NewHeader makes the header of a frame of layer 3 without padding. It has the bit rate that is the nearest to a given one.
//
// Parameters:
//   - sampleRate: the sample rate in Hz.
//   - channels: the number of channels.
//   - bitRate: the bit rate in bits for each second.
func NewHeader(sampleRate, channels int, bitRate int64) (h Header, err error) {
	h = Header{Layer: 3, RateIndex: slices.IndexFunc(sampleRates[:], func(rate int) bool {
		return sampleRate == rate || sampleRate == rate/2 || sampleRate == rate/4
	})}
	if h.RateIndex < 0 {
		return h, errors.New("unsupported sample rate")
	}
	if sampleRate != sampleRates[h.RateIndex] {
		h.LowRate = true
		h.RateIndex += 3 * (sampleRates[h.RateIndex] / sampleRate / 2)
	}
	switch channels {
	case 1:
		h.Mode = Mono
	case 2:
	default:
		return h, errors.New("unsupported number of channels")
	}
	low := 0
	if h.LowRate {
		low = 1
	}
	nearest := int64(math.MaxInt64)
	for i, rate := range bitRates[low][h.Layer-1][1:] {
		if difference := max(1000*int64(rate)-bitRate, bitRate-1000*int64(rate)); difference < nearest {
			nearest, h.BitRateIndex = difference, i+1
		}
	}
	return ParseHeader(h.Encode())
}
