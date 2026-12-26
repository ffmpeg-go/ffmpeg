// AMR decoders
// Copyright (c) 2006-2007 Robert Swain
// Copyright (c) 2009 Colin McQuillan
// Copyright (c) 2010 Marcelo Galvao Povoa
// Copyright (c) 2021 Paul B Mahol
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

// Ported to Go from libavcodec/amr.h, libavcodec/amrnbdec.c, libavcodec/amrwbdec.c and libavcodec/amr_parser.c in FFmpeg 9.1.

// Package amr contains the decoders and the parser for AMR, the speech codecs of mobile phones. AMR-NB has 8000 samples in a
// second and AMR-WB has 16000.
//
// A frame has 20 ms of sound in four subframes. Each subframe has its own pitch, its own pulses and their gains. The package
// celp has the parts that are the same as in other speech codecs. If nobody speaks, the stream has only a few frames, which
// describe the noise in the background. The decoder then makes a noise with these properties (the type noise).
package amr

import (
	"fmt"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiodec"
)

const mostChannels = 2

// format describes one of the two codecs.
type format struct {
	id, name, longName string

	rate, samples int       // The sample rate and the number of samples in a frame.
	sizes         [16]uint8 // The number of bytes in a frame of each mode, with the first byte.
	channel       func() channel
}

// channel is the decoder for one channel.
type channel interface {
	// decode makes the samples of one frame.
	//
	// Parameters:
	//   - dst: the samples.
	//   - mode: the mode of the frame.
	//   - isGood: the frame has no errors.
	//   - data: the bytes after the first byte.
	decode(dst []float32, mode int, isGood bool, data []byte) error
}

var formats = []format{
	{
		"amr_nb", "amrnb", "AMR-NB (Adaptive Multi-Rate NarrowBand)", 8000, 4 * narrowSubframe,
		[16]uint8{13, 14, 16, 18, 20, 21, 27, 32, 6, 1, 1, 1, 1, 1, 1, 1}, newNarrow,
	},
	{
		"amr_wb", "amrwb", "AMR-WB (Adaptive Multi-Rate WideBand)", 16000, 4 * highSubframe,
		[16]uint8{18, 24, 33, 37, 41, 47, 51, 59, 61, 6, 1, 1, 1, 1, 1, 1}, newWide,
	},
}

func init() {
	parser := &avcodec.ParserDescriptor{Name: "amr", New: func() avcodec.FrameParser { return &parser{remaining: -1} }}
	for i := range formats {
		f := &formats[i]
		parser.Codecs = append(parser.Codecs, avcodec.ID(f.id))
		audiodec.Register(audiodec.Codec{
			Name: f.name, ID: avcodec.ID(f.id), LongName: f.longName, ChannelsFromData: true,
			New: func(stream *avcodec.Parameters, _ *avutil.Options) (avcodec.Decoder, error) {
				return newDecoder(f, stream)
			},
		})
	}
	avcodec.RegisterParser(parser)
}

// decoder implements [avcodec.Decoder].
type decoder struct {
	audiodec.Base
	format   *format
	channels []channel
}

// newDecoder makes a decoder.
//
// Parameters:
//   - f: the codec.
//   - stream: the format of the stream.
func newDecoder(f *format, stream *avcodec.Parameters) (avcodec.Decoder, error) {
	d := &decoder{Base: audiodec.NewBase(stream, avutil.SampleFloatPlanar), format: f}
	if d.Channels() > mostChannels {
		return nil, fmt.Errorf("AMR with more than 2 channels is not supported: %w", audiodec.ErrChannels)
	}
	if d.Channels() == 0 {
		d.Stream.Layout = avutil.Mono
	}
	if d.Stream.SampleRate == 0 {
		d.Stream.SampleRate = f.rate
	}
	for range d.Channels() {
		d.channels = append(d.channels, f.channel())
	}
	return d, nil
}

// Decode implements [avcodec.Decoder].
func (d *decoder) Decode(packet *avcodec.Packet, emit func(*avutil.Frame) error) error {
	return d.Run(packet, emit, d.frame)
}

// frame implements [audiodec.FrameFunc].
func (d *decoder) frame(data []byte) (used int, err error) {
	planes := audiodec.Planes[float32](d.NewFrame(d.format.samples))
	for i, c := range d.channels {
		rest := data[used:]
		if len(rest) == 0 {
			return 0, audiodec.ErrPacket
		}
		mode := int(rest[0] >> 3 & 15)
		size := int(d.format.sizes[mode])
		if size > len(rest) {
			return 0, audiodec.ErrPacket
		}
		if err := c.decode(planes[i], mode, rest[0]>>2&1 != 0, rest[1:size]); err != nil {
			return 0, err
		}
		used += size
	}
	return used, nil
}

// unpack collects the bits of the fields. The bits of a frame are in the order of their importance.
//
// Parameters:
//   - fields: the function sets these fields, and clears the other ones.
//   - data: the bits of the frame.
//   - order: for each field, its number of bits, its index and the positions of its bits. A zero is at the end.
func unpack(fields []uint16, data []byte, order []uint16) {
	clear(fields)
	for order[0] != 0 {
		count, v := order[0], uint16(0)
		for _, at := range order[2 : 2+count] {
			v = v<<1 | uint16(data[at>>3]>>(at&7)&1)
		}
		fields[order[1]] = v
		order = order[2+count:]
	}
}

// parser finds the frames of a stream without a container.
type parser struct {
	avcodec.Combiner
	channel   int // The channel of the next part.
	remaining int // The number of bytes of the present part that are in the next data, or -1.
}

// Parse implements [avcodec.FrameParser].
func (p *parser) Parse(parent *avcodec.Parser, stream *avcodec.Parameters, data []byte) (frame []byte, used int) {
	if stream.Layout.Channels == 0 {
		stream.Layout = avutil.Mono
	}
	f := &formats[0]
	if string(stream.ID) == formats[1].id {
		f = &formats[1]
	}
	frame, used = p.Split(parent, data, func(data []byte) int {
		end := 0
		for ; p.channel < stream.Layout.Channels; p.channel++ {
			if p.remaining < 0 {
				if end >= len(data) {
					return avcodec.NotFound
				}
				p.remaining = int(f.sizes[data[end]>>3&15])
			}
			if end += p.remaining; end >= len(data) {
				p.remaining = end - len(data)
				return avcodec.NotFound
			}
			p.remaining = -1
		}
		p.channel = 0
		return end
	})
	parent.Duration = f.samples
	return frame, used
}

// dispersion selects the shape of the pulses. If the voice has a clear pitch, the pulses stay as they are.
type dispersion struct{ last int }

// These are the results of dispersion.choose.
const (
	strongDispersion = iota
	mediumDispersion
	noDispersion
)

// choose returns the strength for a subframe.
//
// Parameters:
//   - gain: the gain for the pitch.
//   - gains: the gains of the last subframes and of this one.
//   - isOnset: the voice starts here.
func (d *dispersion) choose(gain float32, gains []float32, isOnset bool) int {
	strength := noDispersion
	if float64(gain) < 0.6 {
		strength = strongDispersion
	} else if float64(gain) < 0.9 {
		strength = mediumDispersion
	}
	if isOnset {
		return min(strength+1, noDispersion)
	}
	low := 0
	for _, g := range gains {
		if float64(g) < 0.6 {
			low++
		}
	}
	if low > 2 {
		return strongDispersion
	}
	return min(strength, d.last+1)
}
