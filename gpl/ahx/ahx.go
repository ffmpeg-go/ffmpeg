// CRI AHX decoder, parser and bitstream filter
// Copyright (c) 2024 Paul B Mahol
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

// Ported to Go from libavcodec/ahx_parser.c, libavcodec/bsf/ahx_to_mp2.c and libavcodec/mpegaudiodec_float.c in FFmpeg 9.1.

// Package ahx contains the decoder, the parser and the bitstream filter for CRI AHX, which FFmpeg builds only with --enable-gpl.
// AHX is a type of MPEG audio layer 2 in which the frames do not have the zeros at their end.
package ahx

import (
	"github.com/avsuite-go/ffmpeg/avcodec"
	_ "github.com/avsuite-go/ffmpeg/avcodec/mpegaudio" // This package has the decoder that AHX uses.
	"github.com/avsuite-go/ffmpeg/avutil"
)

const (
	id           avcodec.ID = "ahx"
	frameSize               = 1044 // The number of bytes in a frame with all zeros.
	frameSamples            = 1152
	headerSize              = 4
)

func init() {
	avcodec.RegisterDecoder(&avcodec.DecoderDescriptor{
		Descriptor: avcodec.Descriptor{Name: string(id), LongName: "CRI AHX", ID: id, Type: avcodec.Audio}, New: newDecoder,
	})
	avcodec.RegisterParser(&avcodec.ParserDescriptor{
		Name: string(id), Codecs: []avcodec.ID{id}, New: func() avcodec.FrameParser { return new(parser) },
	})
	avcodec.RegisterBitstreamFilter(&avcodec.BitstreamFilterDescriptor{
		Name: "ahx_to_mp2", Codecs: []avcodec.ID{id},
		New: func(format *avcodec.BitstreamFormat, _ *avutil.Options) (avcodec.BitstreamFilter, error) {
			format.ID = "mp2"
			return avcodec.PacketFilter(func(p *avcodec.Packet) error {
				if len(p.Data) < frameSize {
					p.SetBuffer(nil, extend(p.Data))
				}
				return nil
			}), nil
		},
	})
}

// extend returns a frame with the zeros at its end.
//
// Parameters:
//   - data: the frame.
func extend(data []byte) []byte {
	if len(data) >= frameSize {
		return data
	}
	full := make([]byte, frameSize)
	copy(full, data)
	return full
}

// decoder gives the full frames to the decoder for MPEG audio layer 2. The header of a frame does not have the correct sample rate.
type decoder struct {
	avcodec.Decoder
	parameters avcodec.Parameters
}

// newDecoder creates a decoder.
//
// Parameters:
//   - stream: the format of the stream.
//   - options: the options of the decoder.
func newDecoder(stream *avcodec.Parameters, options *avutil.Options) (avcodec.Decoder, error) {
	descriptor, err := avcodec.DecoderByName("mp2float")
	if err != nil {
		return nil, err
	}
	d := &decoder{parameters: *stream}
	d.Decoder, err = descriptor.New(stream, options)
	return d, err
}

// Parameters returns the format of the frames.
func (d *decoder) Parameters() *avcodec.Parameters {
	rate := d.parameters.SampleRate
	if d.parameters = *d.Decoder.Parameters(); rate > 0 {
		d.parameters.SampleRate = rate
	}
	return &d.parameters
}

// Flush implements [avcodec.Flusher].
func (d *decoder) Flush() {
	if flusher, ok := d.Decoder.(avcodec.Flusher); ok {
		flusher.Flush()
	}
}

// Decode implements [avcodec.Decoder].
func (d *decoder) Decode(packet *avcodec.Packet, emit func(*avutil.Frame) error) error {
	if packet == nil {
		return nil
	}
	full := *packet
	full.Data = extend(packet.Data)
	return d.Decoder.Decode(&full, func(f *avutil.Frame) error {
		if d.parameters.SampleRate > 0 {
			f.SampleRate = d.parameters.SampleRate
		}
		return emit(f)
	})
}

// parser finds the limits of the frames. All frames start with the same 4 bytes.
type parser struct {
	avcodec.Combiner
	header uint32
	size   int // The number of bytes in the present frame.
}

// Parse implements [avcodec.FrameParser].
func (p *parser) Parse(parent *avcodec.Parser, _ *avcodec.Parameters, data []byte) (frame []byte, used int) {
	next := avcodec.NotFound
	for i, v := range data {
		p.State = p.State<<8 | uint32(v)
		if p.size++; p.size == headerSize && p.header == 0 {
			p.header = p.State
		}
		if p.size > headerSize && p.State == p.header {
			next, p.size = i-headerSize+1, 0
			break
		}
	}
	frame, isComplete := p.Combine(next, data)
	if !isComplete {
		return nil, len(data)
	}
	parent.Duration, parent.Key = frameSamples, avcodec.KeyYes
	return frame, next
}
