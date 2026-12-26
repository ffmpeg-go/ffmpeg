// Voxware MetaSound decoder
// Copyright (c) 2013 Konstantin Shishkov
// based on TwinVQ decoder
// Copyright (c) 2009 Vitor Sessak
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

// Ported to Go from libavcodec/metasound.c in FFmpeg 9.1.

package twinvq

import (
	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiodec"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

// metaSound is the [variant] for MetaSound.
type metaSound struct{}

// metaSoundFormats contains the bit rate in kilobits per second, the number of channels, and the sample rate for each format.
var metaSoundFormats = map[string][3]int{
	"VX03": {6, 1, 8000}, "VX04": {12, 2, 8000},
	"VOXi": {8, 1, 8000}, "VOXt": {16, 2, 8000},
	"VOXj": {10, 1, 11025}, "VOXu": {20, 2, 11025},
	"VOXk": {16, 1, 16000}, "VOXv": {32, 2, 16000},
	"VOXL": {24, 1, 22050}, "VOXw": {48, 2, 22050},
	"VOXq": {32, 1, 44100}, "VOXx": {64, 2, 44100},
	"VOXr": {40, 1, 44100}, "VOXy": {80, 2, 44100},
	"VOXs": {48, 1, 44100}, "VOXz": {96, 2, 44100},
}

// newMetaSound makes a decoder for MetaSound.
//
// Parameters:
//   - stream: the format of the stream.
//   - options: not used.
func newMetaSound(stream *avcodec.Parameters, options *avutil.Options) (avcodec.Decoder, error) {
	const headerSize, tag = 16, 12
	if len(stream.Extradata) < headerSize {
		return nil, audiodec.ErrHeader
	}
	format, ok := metaSoundFormats[string(stream.Extradata[tag:headerSize])]
	if !ok {
		return nil, audiodec.ErrHeader
	}
	s := *stream
	channels := format[1]
	s.Layout, s.BitRate, s.SampleRate = avutil.DefaultLayout(channels), int64(format[0])*1000, format[2]
	m := findMode(metaSoundModes, channels, s.SampleRate/1000, format[0]/channels)
	return newDecoder(s, metaSound{}, m, 0, mostFrames)
}

// mostPeakVolume implements [variant].
func (metaSound) mostPeakVolume(channels int) float32 {
	if channels == 1 {
		return 20000
	}
	return 25000
}

// extraBits implements [variant].
func (metaSound) extraBits(m *mode) int {
	if m.rate == 6 {
		return 0
	}
	return 2
}

// read implements [variant].
func (metaSound) read(d *decoder, data []byte) error {
	const alignment = 4
	r := bitio.NewLittleReader(data)
	for i := range d.frames {
		if err := d.readFrame(&r, &d.frames[i]); err != nil {
			return err
		}
		r.Skip(-r.Position() & (alignment - 1))
	}
	return nil
}

// envelope implements [variant].
func (metaSound) envelope(v int16, last, weight float32, isMono, hasLast bool) (value, next float32) {
	next = float32(float32(v) / 2048)
	switch {
	case !hasLast:
		value = next + 1
	case isMono:
		value = float32(float64(next+float32(0.5*last)) + 1)
	default:
		value = float32(float64((1-float64(weight))*float64(next)) + float64(float32(weight*last)) + 1)
	}
	if float64(value) < 0.1 {
		value = 0.1
	}
	return value, next
}

// peakFactors contains the factors to calculate the widths of the peaks for each sample rate in kHz.
var peakFactors = map[int]float32{8: 2, 11: 3, 16: 3, 22: 4, 44: 8}

// peaks implements [variant].
func (metaSound) peaks(d *decoder, period, volume int) (width int, factor float32, position func(i int) int) {
	const fraction = 400 // Stereo streams have this number of steps for one coefficient.
	m := d.mode
	isMono := d.Channels() == 1
	// rounded removes the bits after the last step.
	rounded := func(v float64) float64 { return float64(int(float64(v)+0.5)) / fraction }

	ratio := float64(float32(m.size) / float32(m.kilohertz))
	shortest, longest := float32(rounded(ratio*0.2*fraction)), float32(rounded(ratio*0.2*fraction*6))
	if isMono {
		shortest = float32(libm.Log2(ratio * 0.2))
		longest = float32(float64(shortest) + libm.Log2(6))
	}
	distance := shortest + float32(float32(period)*(longest-shortest))/float32(int(1)<<m.periodBits-1)
	if isMono {
		distance = libm.Pow32(2, distance)
	} else {
		distance = float32(rounded(float64(distance * fraction)))
	}
	width = int(peakFactors[m.kilohertz] / (float32(m.size) / distance) * float32(m.shapeSize))
	return width, d.peakVolumes[volume], func(i int) int { return int(float64(float32(i)*distance) + 0.5) }
}
