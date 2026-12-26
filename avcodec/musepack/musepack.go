// Part that the Musepack decoders have in common
//
// Copyright (c) 2006 Konstantin Shishkov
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

// Ported to Go from libavcodec/mpc.c and libavcodec/mpc.h in FFmpeg 9.1.

// Package musepack contains the decoders for the Musepack stream versions 7 and 8.
//
// A frame has 36 samples for each of 32 frequency bands. The levels of a band have one resolution and three scale factors. The
// synthesis filter is that of MPEG Audio.
package musepack

import (
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/mpegaudio"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiodec"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
	"github.com/avsuite-go/ffmpeg/internal/lfg"
)

const (
	bands        = 32
	bandSamples  = 36 // The number of samples of one band in a frame.
	frameSamples = bands * bandSamples
	partSamples  = bandSamples / 3 // The number of samples with the same scale factor.

	noiseResolution = -1         // The resolution of a band that contains noise.
	noiseSeed       = 0xDEADBEEF // The start of the random numbers for the noise.
	vlcBits         = 9          // The size of the first level in all tables for codes.
)

func init() {
	audiodec.Register(
		audiodec.Codec{Name: "mpc7", ID: "musepack7", LongName: "Musepack SV7", New: newDecoder7},
		audiodec.Codec{Name: "mpc8", ID: "musepack8", LongName: "Musepack SV8", New: newDecoder8, ChannelsFromData: true},
	)
}

// channelBand contains the properties of a frequency band in one channel.
type channelBand struct {
	resolution int    // The number of the quantizer. Zero shows that the band is silent.
	reuse      int    // Shows which of the scale factors are equal.
	factors    [3]int // The indices of the scale factors.
}

// common is the part that the two decoders have in common.
type common struct {
	audiodec.Base
	filter *mpegaudio.Synthesis[int32, int16]
	random lfg.Generator

	lastBand      int  // The last band that the stream can use.
	hasMidSide    bool // The stream contains a flag for the sum and the difference of the channels in each band.
	midSide       [bands]bool
	channels      [2][bands]channelBand
	levels        [2][bands][bandSamples]int32
	bandsOfBlocks [2][bandSamples][bands]int32 // The input of the synthesis filter.
}

// newCommon returns the common part for a stream.
//
// Parameters:
//   - stream: the format of the stream.
func newCommon(stream *avcodec.Parameters) common {
	return common{
		Base: audiodec.NewBase(stream, avutil.SampleS16Planar), filter: mpegaudio.NewFixedSynthesis(), random: lfg.New(noiseSeed),
	}
}

// isSilent tells if a band is silent in the two channels.
//
// Parameters:
//   - band: the index of the band.
func (c *common) isSilent(band int) bool {
	return c.channels[0][band].resolution == 0 && c.channels[1][band].resolution == 0
}

// addNoise writes random levels.
//
// Parameters:
//   - levels: the levels of a band.
func (c *common) addNoise(levels *[bandSamples]int32) {
	for i := range levels {
		levels[i] = int32(c.random.Next()&0x3fc) - 510
	}
}

// makeFrame converts the levels to the samples of a frame.
//
// Parameters:
//   - count: the number of bands. The other bands are silent.
func (c *common) makeFrame(count int) *avutil.Frame {
	clear(c.bandsOfBlocks[:])
	for i := range count {
		for channel := range c.channels {
			c.scale(channel, i)
		}
		if c.midSide[i] {
			for j := range bandSamples {
				a, b := &c.bandsOfBlocks[0][j][i], &c.bandsOfBlocks[1][j][i]
				*a, *b = *a+*b, *a-*b
			}
		}
	}
	f := c.NewFrame(frameSamples)
	c.filter.ResetRounding()
	for channel, plane := range audiodec.Planes[int16](f) {
		c.filter.Synthesize(channel, plane, c.bandsOfBlocks[channel][:])
	}
	return f
}

// scale multiplies the levels of a band by the scale factors.
//
// Parameters:
//   - channel: the index of the channel.
//   - band: the index of the band.
func (c *common) scale(channel, band int) {
	b, levels, dst := &c.channels[channel][band], &c.levels[channel][band], &c.bandsOfBlocks[channel]
	if b.resolution == 0 {
		return
	}
	for part, factor := range b.factors {
		scale := stepSizes[b.resolution+1] * scaleFactors[factor&0xff]
		for j := partSamples * part; j < partSamples*(part+1); j++ {
			// A sample that is too large becomes the smallest number, as on x86 processors.
			v := min(max(scale*float32(levels[j]), math.MinInt32), 1<<31)
			dst[j][band] = int32(int64(v))
		}
	}
}

// codesOf makes a table from pairs of a symbol and a length. The codes are in ascending order.
//
// Parameters:
//   - pairs: the pairs.
//   - offset: a number to add to each symbol.
func codesOf(pairs []uint8, offset int32) *bitio.VLC {
	symbols, lengths := make([]uint8, len(pairs)/2), make([]int8, len(pairs)/2)
	for i := range symbols {
		symbols[i], lengths[i] = pairs[2*i], int8(pairs[2*i+1])
	}
	return codesFrom(lengths, symbols, offset)
}

// codesFrom makes a table from lengths and symbols. The codes are in ascending order.
//
// Parameters:
//   - lengths, symbols: the length and the symbol of each code.
//   - offset: a number to add to each symbol.
func codesFrom(lengths []int8, symbols []uint8, offset int32) *bitio.VLC {
	codes := bitio.CodesFromLengths(lengths, symbols)
	for i := range codes {
		codes[i].Symbol += offset
	}
	return bitio.MustVLC(vlcBits, codes)
}
