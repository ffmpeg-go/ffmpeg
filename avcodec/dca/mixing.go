// Copyright (C) 2016 foo86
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

// Ported to Go from libavcodec/dcadec.c in FFmpeg 9.1.

package dca

import (
	"math"
	"slices"

	"github.com/avsuite-go/ffmpeg/avutil"
)

// usualChannels contains the channel for each speaker of DTS.
var usualChannels = [lastSpeaker + 1]avutil.Channel{
	2, 0, 1, 9, 10, 3, 8, 4, 5, 9, 10, 6, 7, 12, 13, 14, 3, 6, 7, 11, 12, 14, 16, 15, 17, 8, 4, 5,
}

// channelOf returns the channel for a speaker.
//
// Parameters:
//   - s: the speaker.
//   - all: all speakers. In an arrangement with wide speakers, the surround channels are the rear channels.
func channelOf(s speaker, all speakerMask) avutil.Channel {
	const rearLeftChannel = 4
	if (all == mask70Wide || all == mask71Wide) && (s == surroundLeft || s == surroundRight) {
		return rearLeftChannel + avutil.Channel(s-surroundLeft)
	}
	return usualChannels[s]
}

// arrange returns the channel layout for a set of speakers, and the speaker for each channel.
//
// Parameters:
//   - all: the speakers.
//   - isCoded: true to keep the order of the speakers in the stream.
func arrange(all speakerMask, isCoded bool) (avutil.ChannelLayout, []speaker) {
	var channels []avutil.Channel
	var speakers []speaker
	for s := range (all & maskAllKnown).speakers {
		c := channelOf(s, all)
		i := len(channels)
		if !isCoded {
			found := false
			if i, found = slices.BinarySearch(channels, c); found {
				continue // Two speakers can have the same channel. Use the first one.
			}
		}
		channels, speakers = slices.Insert(channels, i, c), slices.Insert(speakers, i, s)
	}
	return avutil.OrderedLayout(channels), speakers
}

// downmixMatrix makes the information about the levels for a mix to stereo.
//
// Parameters:
//   - kind: the type of the mix.
//   - all: the speakers of the levels.
//   - layout: the layout of the output.
//   - toLeft, toRight: the levels of each speaker, with 15 bits after the point.
func downmixMatrix(kind mixType, all speakerMask, layout avutil.ChannelLayout, toLeft, toRight []int32) avutil.DownmixMatrix {
	m := avutil.DownmixMatrix{Type: avutil.DownmixLtRt, Channels: all.count()}
	if kind == mixLoRo {
		m.Type = avutil.DownmixLoRo
	}
	channels, i := layout.List(), 0
	for s := range all.speakers {
		if n := slices.Index(channels, channelOf(s, all)); n >= 0 && n < len(m.Levels[0]) {
			m.Levels[0][n], m.Levels[1][n] = float64(toLeft[i])/(1<<15), float64(toRight[i])/(1<<15)
		}
		i++
	}
	return m
}

// isStereo tells if the type is a mix to stereo.
func (t mixType) isStereo() bool { return t == mixLoRo || t == mixLtRt }

// store writes the channels of a frame. The frame must have its sample rate, its layout and its number of samples.
//
// Parameters:
//   - f: the frame.
//   - format: the format of the samples.
//   - speakers: the speaker for each channel.
//   - samples: the samples of the speakers.
//   - convert: the function that converts the samples of one channel.
func store[D int16 | int32 | float32, S any](
	f *avutil.Frame, format avutil.SampleFormat, speakers []speaker, samples *[speakerCount][]S, convert func(dst []D, src []S),
) {
	f.SampleFormat = format
	f.AllocateAudio()
	for i, s := range speakers {
		convert(avutil.View[D](f.Data[i])[:f.Samples], samples[s][:f.Samples])
	}
}

// storeIntegers writes the samples of the integer decoders.
//
// Parameters:
//   - f, speakers, samples: refer to store.
//   - storageBits: the size of the samples in the output. It is 16, 20 or 24.
//   - sourceBits: the size of the samples.
func storeIntegers(f *avutil.Frame, speakers []speaker, samples *[speakerCount][]int32, storageBits, sourceBits int) {
	if storageBits == 16 {
		shift := 16 - sourceBits
		store(f, avutil.SampleS16Planar, speakers, samples, func(dst []int16, src []int32) {
			for i, v := range src {
				dst[i] = int16(min(max(v<<shift, math.MinInt16), math.MaxInt16))
			}
		})
		return
	}
	shift := 24 - sourceBits
	store(f, avutil.SampleS32Planar, speakers, samples, func(dst, src []int32) {
		for i, v := range src {
			dst[i] = limit(v<<shift) << 8
		}
	})
}

// storeFloats writes the samples of the decoders with floating-point numbers. The parameters are those of store.
func storeFloats(f *avutil.Frame, speakers []speaker, samples *[speakerCount][]float32) {
	store(f, avutil.SampleFloatPlanar, speakers, samples, func(dst, src []float32) { copy(dst, src) })
}
