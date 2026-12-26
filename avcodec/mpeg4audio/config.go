// Configuration of MPEG-4 audio
// Copyright (c) 2008 Baptiste Coudurier <baptiste.coudurier@free.fr>
// Copyright (c) 2009 Alex Converse <alex.converse@gmail.com>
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

// Ported to Go from libavcodec/mpeg4audio.c and libavcodec/mpeg4audio_sample_rates.h in FFmpeg 9.1.

// Package mpeg4audio reads the configuration that AAC and the other codecs of MPEG-4 audio have.
package mpeg4audio

import (
	"fmt"
	"slices"

	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// ObjectType is a codec of MPEG-4 audio, or a tool that extends a codec.
type ObjectType int

// These are values of [ObjectType]. The numbers are the numbers in the standard.
const (
	None    ObjectType = 0
	AACMain ObjectType = 1
	AACLC   ObjectType = 2
	AACSSR  ObjectType = 3
	AACLTP  ObjectType = 4
	SBR     ObjectType = 5 // Spectral band replication, which extends AAC.
	ERAACLC ObjectType = 17
	ERBSAC  ObjectType = 22
	ERAACLD ObjectType = 23
	PS      ObjectType = 29 // Parametric stereo, which extends AAC with SBR.
	escape  ObjectType = 31
	Layer1  ObjectType = 32
	Layer2  ObjectType = 33
	Layer3  ObjectType = 34
	ALS     ObjectType = 36

	ERAACELD ObjectType = 39
	USAC     ObjectType = 42
)

// Presence tells if a stream uses a tool.
type Presence int

// These are the values of [Presence].
const (
	Unknown Presence = iota - 1 // The configuration does not tell it.
	Absent
	Present
)

// Config is the configuration of a stream.
type Config struct {
	Object        ObjectType
	RateIndex     int
	SampleRate    int
	ChannelConfig int // The layout of the channels, or zero if a different element describes it.
	Channels      int // The number of channels, or zero if it is not known.

	SBR, PS          Presence
	Extension        ObjectType // [SBR], or zero.
	ExtensionIndex   int
	ExtensionRate    int // The sample rate of the output with the extension, or zero.
	ExtensionChannel int

	ShortFrames bool // The frames have fewer samples than usual.
	FrameLength int  // The number of samples in a frame, or zero if it is not known.

	Size int // The position in bits at which the configuration of the codec starts.
}

// SampleRates lists the sample rates. The position in the list is the number in the configuration.
var SampleRates = [16]int{96000, 88200, 64000, 48000, 44100, 32000, 24000, 22050, 16000, 12000, 11025, 8000, 7350}

// channelCounts lists the numbers of channels for the layouts in the configuration.
var channelCounts = [15]int{0, 1, 2, 3, 4, 5, 6, 8, 0, 0, 0, 7, 8, 24, 8}

// ChannelConfig returns the number of the first layout with a number of channels. The result is zero if there is none.
//
// Parameters:
//   - channels: the number of channels.
func ChannelConfig(channels int) int { return max(slices.Index(channelCounts[:], channels), 0) }

// Channels returns the number of channels for a layout in the configuration. The result is zero if the number is not known.
//
// Parameters:
//   - config: the number of the layout, from 0 to 14.
func Channels(config int) int { return channelCounts[config] }

// Parse reads the configuration.
//
// Parameters:
//   - data: the configuration.
//   - extended: true to look for an extension after the usual configuration.
func Parse(data []byte, extended bool) (Config, error) {
	r := bitio.NewReader(data)
	if len(data) == 0 {
		return Config{}, fmt.Errorf("the MPEG-4 audio configuration is empty: %w", avutil.ErrInvalidData)
	}
	return Read(&r, extended)
}

// Read reads the configuration from a stream of bits. Refer to [Parse].
//
// Parameters:
//   - r: the stream of bits.
//   - extended: true to look for an extension after the usual configuration.
func Read(r *bitio.Reader, extended bool) (Config, error) {
	c, start := Config{SBR: Unknown, PS: Unknown}, r.Position()
	c.Object = readObject(r)
	c.SampleRate, c.RateIndex = readRate(r)
	if c.ChannelConfig = int(r.Bits(4)); c.ChannelConfig >= len(channelCounts) {
		return c, fmt.Errorf("invalid channel configuration %d: %w", c.ChannelConfig, avutil.ErrInvalidData)
	}
	c.Channels = channelCounts[c.ChannelConfig]
	// An old form of MP3 in MP4 files uses the number of parametric stereo.
	oldMP3 := r.Peek(3)&3 != 0 && r.Peek(9)&0x3F == 0
	if c.Object == SBR || c.Object == PS && !oldMP3 {
		if c.Object == PS {
			c.PS = Present
		}
		c.Extension, c.SBR = SBR, Present
		c.ExtensionRate, c.ExtensionIndex = readRate(r)
		if c.Object = readObject(r); c.Object == ERBSAC {
			c.ExtensionChannel = int(r.Bits(4))
		}
	}
	c.Size = r.Position() - start
	if c.Object == ALS {
		r.Skip(5)
		if r.Peek(24) != 'A'<<16|'L'<<8|'S' {
			r.Skip(24)
		}
		c.Size = r.Position() - start
		if err := c.readALS(r); err != nil {
			return c, err
		}
	}
	c.readFrameLength(r)
	if c.Extension != SBR && extended {
		c.findExtension(r)
	}
	if c.SBR == Absent || c.PS == Unknown && c.Object != AACLC || c.Channels > 1 {
		c.PS = Absent
	}
	return c, nil
}

// readObject reads the type of a codec.
//
// Parameters:
//   - r: the stream of bits.
func readObject(r *bitio.Reader) ObjectType {
	if object := ObjectType(r.Bits(5)); object != escape {
		return object
	}
	return ObjectType(32 + r.Bits(6))
}

// readRate reads a sample rate and its number in the table.
//
// Parameters:
//   - r: the stream of bits.
func readRate(r *bitio.Reader) (rate, index int) {
	if index = int(r.Bits(4)); index == 15 {
		return int(r.Bits(24)), index
	}
	return SampleRates[index], index
}

// readALS reads the sample rate and the number of channels of MPEG-4 ALS, because some old files have incorrect values
// at the usual position.
//
// Parameters:
//   - r: the stream of bits.
func (c *Config) readALS(r *bitio.Reader) error {
	if r.Left() < 112 || r.Bits(32) != 'A'<<24|'L'<<16|'S'<<8 {
		return fmt.Errorf("the ALS configuration is not correct: %w", avutil.ErrInvalidData)
	}
	if c.SampleRate = int(int32(r.Bits(32))); c.SampleRate <= 0 {
		return fmt.Errorf("invalid sample rate %d: %w", c.SampleRate, avutil.ErrInvalidData)
	}
	r.Skip(32) // The number of samples.
	c.ChannelConfig, c.Channels = 0, int(r.Bits(16))+1
	return nil
}

// readFrameLength reads the number of samples in a frame.
//
// Parameters:
//   - r: the stream of bits.
func (c *Config) readFrameLength(r *bitio.Reader) {
	// flagged reads a flag that selects one of two lengths.
	flagged := func(short, long int) {
		c.FrameLength = long
		if c.ShortFrames = r.Flag(); c.ShortFrames {
			c.FrameLength = short
		}
	}
	switch c.Object {
	case AACMain, AACLC, AACSSR, AACLTP, ERAACLC:
		flagged(960, 1024)
	case ERAACLD, ERAACELD:
		flagged(480, 512)
	case USAC:
		if r.Bits(5) == 0x1F {
			r.Skip(24) // The sample rate.
		}
		mode := r.Bits(3)
		c.ShortFrames = mode == 0 || mode == 2
		if c.FrameLength = 1024; c.ShortFrames {
			c.FrameLength = 768
		}
		switch mode { // The ratio between the sample rates of the output and of the codec.
		case 2:
			c.FrameLength = c.FrameLength * 8 / 3
		case 3:
			c.FrameLength *= 2
		}
	}
}

// findExtension looks for the marker of an extension. Old decoders ignore the extension.
//
// Parameters:
//   - r: the stream of bits.
func (c *Config) findExtension(r *bitio.Reader) {
	for ; r.Left() > 15; r.Skip(1) {
		if r.Peek(11) != 0x2B7 {
			continue
		}
		r.Skip(11)
		if c.Extension = readObject(r); c.Extension == SBR {
			if c.SBR = Presence(r.Bit()); c.SBR == Present {
				if c.ExtensionRate, c.ExtensionIndex = readRate(r); c.ExtensionRate == c.SampleRate {
					c.SBR = Unknown
				}
			}
		}
		if r.Left() > 11 && r.Bits(11) == 0x548 {
			c.PS = Presence(r.Bit())
		}
		return
	}
}
