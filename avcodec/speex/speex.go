// Copyright 2002-2008  Xiph.org Foundation
// Copyright 2002-2008  Jean-Marc Valin
// Copyright 2005-2007  Analog Devices Inc.
// Copyright 2005-2008  Commonwealth Scientific and Industrial Research Organisation (CSIRO)
// Copyright 1993, 2002, 2006 David Rowe
// Copyright 2003       EpicGames
// Copyright 1992-1994  Jutta Degener, Carsten Bormann
//
// Redistribution and use in source and binary forms, with or without
// modification, are permitted provided that the following conditions
// are met:
//
// - Redistributions of source code must retain the above copyright
// notice, this list of conditions and the following disclaimer.
//
// - Redistributions in binary form must reproduce the above copyright
// notice, this list of conditions and the following disclaimer in the
// documentation and/or other materials provided with the distribution.
//
// - Neither the name of the Xiph.org Foundation nor the names of its
// contributors may be used to endorse or promote products derived from
// this software without specific prior written permission.
//
// THIS SOFTWARE IS PROVIDED BY THE COPYRIGHT HOLDERS AND CONTRIBUTORS
// ``AS IS'' AND ANY EXPRESS OR IMPLIED WARRANTIES, INCLUDING, BUT NOT
// LIMITED TO, THE IMPLIED WARRANTIES OF MERCHANTABILITY AND FITNESS FOR
// A PARTICULAR PURPOSE ARE DISCLAIMED.  IN NO EVENT SHALL THE FOUNDATION OR
// CONTRIBUTORS BE LIABLE FOR ANY DIRECT, INDIRECT, INCIDENTAL, SPECIAL,
// EXEMPLARY, OR CONSEQUENTIAL DAMAGES (INCLUDING, BUT NOT LIMITED TO,
// PROCUREMENT OF SUBSTITUTE GOODS OR SERVICES; LOSS OF USE, DATA, OR
// PROFITS; OR BUSINESS INTERRUPTION) HOWEVER CAUSED AND ON ANY THEORY OF
// LIABILITY, WHETHER IN CONTRACT, STRICT LIABILITY, OR TORT (INCLUDING
// NEGLIGENCE OR OTHERWISE) ARISING IN ANY WAY OUT OF THE USE OF THIS
// SOFTWARE, EVEN IF ADVISED OF THE POSSIBILITY OF SUCH DAMAGE.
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

// Ported to Go from libavcodec/speexdec.c in FFmpeg 9.1.

// Package speex contains the decoder for Speex, a free speech codec for voice over IP and for files.
//
// A frame has 20 ms. Its base is a CELP codec for 8000 samples in a second, with eight rates. For 16000 and 32000 samples in a
// second, one or two more layers contain the higher band. A filter bank joins the bands. Stereo sound is a mono signal with the
// volume of each channel.
package speex

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiodec"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

const (
	order        = 10 // The number of coefficients in the base layer.
	wideOrder    = 8  // The number of coefficients in the other layers.
	baseFrame    = 160
	subframe     = 40
	subframes    = 4
	mostPerBlock = 64 // The largest number of frames in a packet.
	terminator   = 15
)

const id = avcodec.ID("speex")

func init() {
	audiodec.Register(audiodec.Codec{Name: string(id), LongName: "Speex", ChannelsFromData: true, New: newDecoder})
}

// header contains the properties of a stream.
type header struct {
	mode      int // The number of layers above the base layer.
	rate      int
	channels  int
	bitRate   int
	frameSize int // The number of samples in a frame.
	frames    int // The largest number of frames in a packet.
}

// parseHeader reads the header from an Ogg file.
//
// Parameters:
//   - data: the header.
func parseHeader(data []byte) (h header, ok bool) {
	const size = 72
	start := bytes.Index(data, []byte("Speex   "))
	if start < 0 || len(data)-start < size {
		return h, false
	}
	number := func(at int) int { return int(int32(binary.LittleEndian.Uint32(data[start+at:]))) }
	h = header{
		rate: number(36), mode: number(40), channels: number(48), bitRate: number(52), frameSize: number(56), frames: number(64),
	}
	if h.rate <= 0 || h.mode < 0 || h.mode > 2 || number(44) != 4 || h.channels <= 0 || h.channels > 2 {
		return h, false
	}
	double := 0 // The highest mode has the size of a frame of its lower band.
	if h.mode == 2 {
		double = 1
	}
	if h.frameSize < baseFrame<<double || h.frames <= 0 || h.frames > mostPerBlock {
		return h, false
	}
	h.frameSize = min(h.frameSize<<double, baseFrame<<h.mode)
	return h, true
}

// decoder implements [avcodec.Decoder].
type decoder struct {
	audiodec.Base
	header
	packetSize int // The size of the data in a packet of 62 bytes, or 0 if all bytes are data.
	layer      layer
	stereo     stereo
	samples    []float32
}

// spxn is the tag of the codec in some FLV and MOV files. The size of the packets is constant there.
const spxn = 'S' | 'P'<<8 | 'X'<<16 | 'N'<<24

// newDecoder makes a decoder.
//
// Parameters:
//   - stream: the format of the stream.
func newDecoder(stream *avcodec.Parameters, _ *avutil.Options) (avcodec.Decoder, error) {
	d := &decoder{Base: audiodec.NewBase(stream, avutil.SampleFloat)}
	if len(stream.Extradata) >= 80 {
		var ok bool
		if d.header, ok = parseHeader(stream.Extradata); !ok {
			return nil, fmt.Errorf("invalid Speex header: %w", avutil.ErrInvalidData)
		}
	} else {
		d.header = header{rate: stream.SampleRate, channels: stream.Layout.Channels, mode: 2, frames: mostPerBlock}
		if d.channels <= 0 || d.channels > 2 {
			return nil, fmt.Errorf("Speex with %d channels: %w", d.channels, audiodec.ErrChannels)
		}
		switch d.rate {
		case 8000:
			d.mode = 0
		case 16000:
			d.mode = 1
		}
		d.frameSize = baseFrame << d.mode
	}
	if stream.Tag == spxn {
		if len(stream.Extradata) < 47 {
			return nil, fmt.Errorf("the Speex header is missing: %w", avutil.ErrInvalidData)
		}
		sizes := [11]int{5, 10, 15, 20, 20, 28, 28, 38, 38, 46, 62}
		quality := int(stream.Extradata[37])
		if quality >= len(sizes) {
			return nil, fmt.Errorf("the Speex quality %d is not supported: %w", quality, avutil.ErrInvalidData)
		}
		d.packetSize = sizes[quality]
		d.header = header{rate: stream.SampleRate, channels: 1, bitRate: d.bitRate, frameSize: baseFrame, frames: 1}
	}
	if d.rate <= 0 {
		return nil, fmt.Errorf("invalid sample rate %d: %w", d.rate, avutil.ErrInvalidData)
	}
	if d.bitRate > 0 {
		d.Stream.BitRate = int64(d.bitRate)
	}
	d.Stream.Layout = avutil.ChannelLayout{Channels: d.channels}
	d.Stream.SampleRate = d.rate

	d.stereo = stereo{balance: 1, ratio: 0.5, left: 1, right: 1}
	d.layer = newBaseLayer(&d.stereo)
	if d.mode >= 1 {
		d.layer = newBandLayer(d.layer, baseFrame, 0.9, wideModes[:])
	}
	if d.mode == 2 {
		d.layer = newBandLayer(d.layer, 2*baseFrame, 0.7, wideModes[:2])
	}
	d.samples = make([]float32, d.frames*d.frameSize*d.channels)
	return d, nil
}

// Decode implements [avcodec.Decoder].
func (d *decoder) Decode(packet *avcodec.Packet, emit func(*avutil.Frame) error) error {
	return d.Run(packet, emit, d.packet)
}

// packet implements [audiodec.FrameFunc]. It decodes all frames of a packet.
func (d *decoder) packet(data []byte) (int, error) {
	if d.packetSize != 0 && len(data) == 62 {
		data = data[:d.packetSize]
	}
	r := bitio.NewReader(data)
	count := 0
	for count < d.frames {
		out := d.samples[count*d.frameSize*d.channels:][:d.frameSize*d.channels]
		if err := d.layer.decode(&r, out[:d.frameSize], nil); err != nil {
			return 0, err
		}
		if d.channels == 2 {
			d.stereo.apply(out)
		}
		count++
		if r.Left() < 5 || r.Peek(5) == terminator {
			break
		}
	}
	dst := audiodec.Planes[float32](d.NewFrame(count * d.frameSize))[0]
	for i := range dst {
		dst[i] = float32(d.samples[i] / 32768)
	}
	return (r.Position() + 7) / 8, nil
}

// stereo changes a mono signal to a stereo signal.
type stereo struct {
	balance     float32 // The energy of the left channel divided by that of the right channel.
	ratio       float32 // The energy of the sum of the channels divided by the sum of their energies.
	left, right float32 // The present volume of each channel.
}

// read reads the parameters.
//
// Parameters:
//   - r: the bits.
func (s *stereo) read(r *bitio.Reader) {
	sign := float32(1)
	if r.Flag() {
		sign = -1
	}
	s.balance = libm.Exp64To32(float64(float32(sign * 0.25 * float32(r.Bits(5)))))
	s.ratio = energyRatios[r.Bits(2)]
}

// apply changes a block of samples.
//
// Parameters:
//   - samples: the mono samples in the first half. The function writes the samples of both channels in turn.
func (s *stereo) apply(samples []float32) {
	right := 1 / sqrt(float32(s.ratio*(1+s.balance)))
	left := sqrt(s.balance) * right
	for i := len(samples)/2 - 1; i >= 0; i-- {
		v := samples[i]
		s.left = float32(s.left*0.98) + float32(left*0.02)
		s.right = float32(s.right*0.98) + float32(right*0.02)
		samples[2*i], samples[2*i+1] = s.left*v, s.right*v
	}
}

// sqrt returns the square root.
//
// Parameters:
//   - v: the number.
func sqrt(v float32) float32 { return float32(math.Sqrt(float64(v))) }
