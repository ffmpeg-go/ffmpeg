// SIPR / ACELP.NET decoder
//
// Copyright (c) 2008 Vladimir Voroshilov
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

// Ported to Go from libavcodec/sipr.c and libavcodec/sipr_parser.c in FFmpeg 9.1.

// Package sipr contains the decoder and the parser for SIPR (ACELP.NET), a speech codec of RealAudio.
//
// There are three modes with 8000 samples in a second and one mode with 16000. Each mode has a constant rate. All modes are ACELP
// codecs: the excitation is a part of the last excitation, together with some pulses.
package sipr

import (
	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiodec"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

const (
	mostSubframes = 5
	mostPulses    = 10
)

const id = avcodec.ID("sipr")

func init() {
	audiodec.Register(audiodec.Codec{
		Name: string(id), LongName: "RealAudio SIPR / ACELP.NET", ChannelsFromData: true, New: newDecoder,
	})
	avcodec.RegisterParser(&avcodec.ParserDescriptor{
		Name: string(id), Codecs: []avcodec.ID{id}, New: func() avcodec.FrameParser { return &parser{} },
	})
}

// mode describes the frames of a rate. The numbers of bits are for each value.
type mode struct {
	size          int // The number of bytes in a packet.
	frames        int // The number of frames in a packet.
	subframes     int
	subframe      int // The number of samples in a subframe.
	predictorBits int
	vectorBits    [5]int
	lagBits       []int // There is one number for each subframe.
	pitchGainBits int
	pulseBits     []int // There is one number for each code of the pulses.
	gainBits      int
	sharpness     float32 // The factor for the repetition of the pulses.
}

var (
	mode16k = mode{
		size: 20, frames: 1, subframes: 2, subframe: wideSubframe, predictorBits: 1, vectorBits: [5]int{7, 8, 7, 7, 7},
		lagBits: []int{9, 6}, pitchGainBits: 4, pulseBits: []int{4, 5, 4, 5, 4, 5, 4, 5, 4, 5}, gainBits: 5,
	}
	mode8k5 = mode{
		size: 19, frames: 1, subframes: 3, subframe: narrowSubframe, vectorBits: [5]int{6, 7, 7, 7, 5},
		lagBits: []int{8, 5, 5}, pulseBits: []int{9, 9, 9}, gainBits: 7, sharpness: 0.8,
	}
	mode6k5 = mode{
		size: 29, frames: 2, subframes: 3, subframe: narrowSubframe, vectorBits: [5]int{6, 7, 7, 7, 5},
		lagBits: []int{8, 5, 5}, pulseBits: []int{5, 5, 5}, gainBits: 7, sharpness: 0.8,
	}
	mode5k0 = mode{
		size: 37, frames: 2, subframes: 5, subframe: narrowSubframe, vectorBits: [5]int{6, 7, 7, 7, 5},
		lagBits: []int{8, 5, 8, 5, 5}, pulseBits: []int{10}, gainBits: 7, sharpness: 0.85,
	}
)

// findMode returns the mode of a stream. If the size of a packet is not known, the bit rate gives the mode.
//
// Parameters:
//   - stream: the format of the stream.
func findMode(stream *avcodec.Parameters) *mode {
	for _, m := range []*mode{&mode16k, &mode8k5, &mode6k5, &mode5k0} {
		if stream.BlockAlign == m.size {
			return m
		}
	}
	switch {
	case stream.BitRate > 12200:
		return &mode16k
	case stream.BitRate > 7500:
		return &mode8k5
	case stream.BitRate > 5750:
		return &mode6k5
	}
	return &mode5k0
}

// parser divides a stream into packets. It implements [avcodec.FrameParser].
type parser struct{ avcodec.Combiner }

// Parse implements [avcodec.FrameParser].
func (p *parser) Parse(parent *avcodec.Parser, stream *avcodec.Parameters, data []byte) (frame []byte, used int) {
	return p.Split(parent, data, func(data []byte) int { return min(findMode(stream).size, len(data)) })
}

// codes contains the values of a frame.
type codes struct {
	predictor int
	vectors   [5]int
	subframes [mostSubframes]subframeCodes
}

// subframeCodes contains the values of a subframe.
type subframeCodes struct {
	lag, pitchGain, gain int
	pulses               [mostPulses]uint16
}

// read reads the values of a frame.
//
// Parameters:
//   - r: the bits.
//   - m: the mode.
func (c *codes) read(r *bitio.LittleReader, m *mode) {
	c.predictor = int(r.Bits(m.predictorBits))
	for i, bits := range m.vectorBits {
		c.vectors[i] = int(r.Bits(bits))
	}
	for i, bits := range m.lagBits {
		s := &c.subframes[i]
		s.lag = int(r.Bits(bits))
		s.pitchGain = int(r.Bits(m.pitchGainBits))
		for k, bits := range m.pulseBits {
			s.pulses[k] = uint16(r.Bits(bits))
		}
		s.gain = int(r.Bits(m.gainBits))
	}
}

// synthesizer calculates the samples of a frame.
type synthesizer interface {
	// frame decodes a frame.
	//
	// Parameters:
	//   - dst: the samples.
	//   - c: the values of the frame.
	frame(dst []float32, c *codes)
}

// decoder implements [avcodec.Decoder].
type decoder struct {
	audiodec.Base
	mode *mode
	synthesizer
}

// newDecoder makes a decoder.
//
// Parameters:
//   - stream: the format of the stream.
func newDecoder(stream *avcodec.Parameters, _ *avutil.Options) (avcodec.Decoder, error) {
	d := &decoder{Base: audiodec.NewBase(stream, avutil.SampleFloat), mode: findMode(stream)}
	d.Stream.Layout = avutil.Mono
	if d.mode == &mode16k {
		d.synthesizer = newWide()
	} else {
		d.synthesizer = newNarrow(d.mode)
	}
	return d, nil
}

// Decode implements [avcodec.Decoder].
func (d *decoder) Decode(packet *avcodec.Packet, emit func(*avutil.Frame) error) error {
	return d.Run(packet, emit, d.packet)
}

// packet implements [audiodec.FrameFunc].
func (d *decoder) packet(data []byte) (int, error) {
	m := d.mode
	if len(data) < m.size {
		return 0, audiodec.ErrPacket
	}
	count := m.subframes * m.subframe
	samples := audiodec.Planes[float32](d.NewFrame(m.frames * count))[0]
	r := bitio.NewLittleReader(data[:m.size])
	for i := range m.frames {
		var c codes
		c.read(&r, m)
		d.frame(samples[i*count:(i+1)*count], &c)
	}
	return m.size, nil
}
