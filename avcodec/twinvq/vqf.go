// TwinVQ decoder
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

// Ported to Go from libavcodec/twinvqdec.c in FFmpeg 9.1.

package twinvq

import (
	"encoding/binary"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiodec"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// vqf is the [variant] for TwinVQ.
type vqf struct{}

// newTwinVQ makes a decoder for TwinVQ.
//
// Parameters:
//   - stream: the format of the stream.
//   - options: not used.
func newTwinVQ(stream *avcodec.Parameters, options *avutil.Options) (avcodec.Decoder, error) {
	const (
		headerSize = 12
		lowest     = 8 // The limits of the sample rate in kHz.
		highest    = 44
		firstBits  = 8 // The number of bits before the first frame.
	)
	if len(stream.Extradata) < headerSize {
		return nil, audiodec.ErrHeader
	}
	// field returns a number from the header.
	field := func(i int) uint32 { return binary.BigEndian.Uint32(stream.Extradata[4*i:]) }
	channels, bitRate, kilohertz := field(0)+1, field(1)*1000, field(2)
	if kilohertz < lowest || kilohertz > highest || channels < 1 || channels > mostChannels {
		return nil, audiodec.ErrHeader
	}
	m := findMode(modes, int(channels), int(kilohertz), int(bitRate/(1000*channels)))
	if m == nil {
		return nil, avutil.ErrUnsupported
	}
	s := *stream
	s.Layout, s.BitRate, s.SampleRate = avutil.DefaultLayout(int(channels)), int64(bitRate), int(kilohertz)*1000
	if kilohertz%11 == 0 { // The rates 11025, 22050 and 44100 Hz are not multiples of 1000 Hz.
		s.SampleRate = int(kilohertz) / 11 * 11025
	}
	return newDecoder(s, vqf{}, m, firstBits, 1)
}

// mostPeakVolume implements [variant].
func (vqf) mostPeakVolume(int) float32 { return 25000 }

// extraBits implements [variant].
func (vqf) extraBits(*mode) int { return 0 }

// read implements [variant].
func (vqf) read(d *decoder, data []byte) error {
	r := bitio.NewReader(data)
	r.Skip(int(r.Bits(8)))
	return d.readFrame(&r, &d.frames[0])
}

// envelope implements [variant].
func (vqf) envelope(v int16, last, weight float32, isMono, hasLast bool) (value, next float32) {
	next = float32(float32(v) / 4096)
	value = next + 1
	if hasLast {
		value = float32(float64((1-float64(weight))*float64(next)) + float64(float32(weight*last)) + 1)
	}
	if value < -1 {
		value = 1
	}
	return value, next
}

// peaks implements [variant].
func (vqf) peaks(d *decoder, period, volume int) (width int, factor float32, position func(i int) int) {
	const fraction = 400 // The period has this number of steps for one coefficient.
	m := d.mode
	shortest := rounded(fraction/5*m.size, m.kilohertz)
	longest := rounded(fraction/5*6*m.size, m.kilohertz)
	period = shortest + rounded(period*(longest-shortest), 1<<m.periodBits-1)
	if m.kilohertz == 22 && m.rate == 32 {
		width = rounded((period+2*fraction)*m.peakWidth, fraction*m.size)
	} else {
		width = period * m.peakWidth / (fraction * m.size)
	}
	// The encoder uses a number with 32 bits. This has an effect on the rounding.
	distance := float64(float32(float64(period) / fraction))
	return width, d.peakVolumes[volume], func(i int) int { return int(float64(float64(i)*distance) + 0.5) }
}

// rounded returns the rounded result of a division.
//
// Parameters:
//   - a: the dividend, which is not negative.
//   - b: the divisor.
func rounded(a, b int) int { return (a + b/2) / b }
