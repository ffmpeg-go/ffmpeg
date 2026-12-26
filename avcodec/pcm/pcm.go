// PCM codecs
// Copyright (c) 2001 Fabrice Bellard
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

// Ported to Go from libavcodec/pcm.c in FFmpeg 9.1.

// Package pcm contains the decoders and encoders for PCM audio.
//
// All codecs use the same decoder and encoder types. Only the functions that convert a run of samples are
// different.
package pcm

import (
	"errors"
	"fmt"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// samples converts runs of samples. The number of samples in dst and src is the same. Samples in frames have
// the byte order of the machine.
type samples struct {
	decode func(dst, src []byte) // From a packet to a frame.
	encode func(dst, src []byte) // From a frame to a packet. Nil if FFmpeg has no encoder.
}

// format describes a PCM codec.
type format struct {
	name     string // The name without "pcm_".
	longName string
	sample   avutil.SampleFormat // The format in a frame.
	samples
}

// formats lists all codecs.
var formats = []format{
	{"alaw", "PCM A-law / G.711 A-law", avutil.SampleS16, alaw.samples()},
	{"f16le", "PCM 16.8 floating point little-endian", avutil.SampleFloat, samples{decode: integer(4, little, signed).decode}},
	{"f24le", "PCM 24.0 floating point little-endian", avutil.SampleFloat, samples{decode: integer(4, little, signed).decode}},
	{"f32be", "PCM 32-bit floating point big-endian", avutil.SampleFloat, integer(4, big, signed)},
	{"f32le", "PCM 32-bit floating point little-endian", avutil.SampleFloat, integer(4, little, signed)},
	{"f64be", "PCM 64-bit floating point big-endian", avutil.SampleDouble, integer(8, big, signed)},
	{"f64le", "PCM 64-bit floating point little-endian", avutil.SampleDouble, integer(8, little, signed)},
	{"mulaw", "PCM mu-law / G.711 mu-law", avutil.SampleS16, mulaw.samples()},
	// A frame always has unsigned 8-bit samples. Thus the codec with signed samples changes the sign.
	{"s8", "PCM signed 8-bit", avutil.SampleU8, integer(1, little, unsigned)},
	{"s8_planar", "PCM signed 8-bit planar", avutil.SampleU8Planar, integer(1, little, unsigned)},
	{"s16be", "PCM signed 16-bit big-endian", avutil.SampleS16, integer(2, big, signed)},
	{"s16be_planar", "PCM signed 16-bit big-endian planar", avutil.SampleS16Planar, integer(2, big, signed)},
	{"s16le", "PCM signed 16-bit little-endian", avutil.SampleS16, integer(2, little, signed)},
	{"s16le_planar", "PCM signed 16-bit little-endian planar", avutil.SampleS16Planar, integer(2, little, signed)},
	{"s24be", "PCM signed 24-bit big-endian", avutil.SampleS32, integer24(big, signed)},
	{"s24daud", "PCM D-Cinema audio signed 24-bit", avutil.SampleS16, samples{decodeDaud, encodeDaud}},
	{"s24le", "PCM signed 24-bit little-endian", avutil.SampleS32, integer24(little, signed)},
	{"s24le_planar", "PCM signed 24-bit little-endian planar", avutil.SampleS32Planar, integer24(little, signed)},
	{"s32be", "PCM signed 32-bit big-endian", avutil.SampleS32, integer(4, big, signed)},
	{"s32le", "PCM signed 32-bit little-endian", avutil.SampleS32, integer(4, little, signed)},
	{"s32le_planar", "PCM signed 32-bit little-endian planar", avutil.SampleS32Planar, integer(4, little, signed)},
	{"s64be", "PCM signed 64-bit big-endian", avutil.SampleS64, integer(8, big, signed)},
	{"s64le", "PCM signed 64-bit little-endian", avutil.SampleS64, integer(8, little, signed)},
	{"sga", "PCM SGA", avutil.SampleU8, samples{decode: decodeSGA}},
	{"u8", "PCM unsigned 8-bit", avutil.SampleU8, integer(1, little, signed)},
	{"u16be", "PCM unsigned 16-bit big-endian", avutil.SampleS16, integer(2, big, unsigned)},
	{"u16le", "PCM unsigned 16-bit little-endian", avutil.SampleS16, integer(2, little, unsigned)},
	{"u24be", "PCM unsigned 24-bit big-endian", avutil.SampleS32, integer24(big, unsigned)},
	{"u24le", "PCM unsigned 24-bit little-endian", avutil.SampleS32, integer24(little, unsigned)},
	{"u32be", "PCM unsigned 32-bit big-endian", avutil.SampleS32, integer(4, big, unsigned)},
	{"u32le", "PCM unsigned 32-bit little-endian", avutil.SampleS32, integer(4, little, unsigned)},
	{"vidc", "PCM Archimedes VIDC", avutil.SampleS16, vidc.samples()},
}

func init() {
	for i := range formats {
		f := &formats[i]
		d := avcodec.Descriptor{Name: "pcm_" + f.name, LongName: f.longName, ID: f.id(), Type: avcodec.Audio}
		avcodec.RegisterDecoder(&avcodec.DecoderDescriptor{Descriptor: d, New: f.newDecoder})
		if f.encode != nil {
			avcodec.RegisterEncoder(&avcodec.EncoderDescriptor{
				Descriptor: d, SampleFormats: []avutil.SampleFormat{f.sample}, AnyFrameSize: true, New: f.newEncoder,
			})
		}
	}
}

// id returns the identifier of the codec.
func (f *format) id() avcodec.ID { return avcodec.ID("pcm_" + f.name) }

// sameBytes tells if a frame and a packet have the same contents. Then they can share memory.
func (f *format) sameBytes() bool {
	switch f.name {
	case "u8":
		return true
	case "s16le", "s32le", "s64le", "f32le", "f64le":
		return machine == little
	}
	return false
}

// scaled tells if the decoder must multiply the samples to get the usual range from -1 to 1.
func (f *format) scaled() bool { return f.name == "f16le" || f.name == "f24le" }

// codec is the part that the decoder and the encoder have in common.
type codec struct {
	format     *format
	parameters avcodec.Parameters
	sampleSize int // The number of bytes in one encoded sample of one channel.
}

// newCodec makes the common part of a decoder or an encoder.
//
// Parameters:
//   - stream: the format of the stream.
func (f *format) newCodec(stream *avcodec.Parameters) (codec, error) {
	c := codec{f, *stream, f.id().BitsPerSample() / 8}
	if stream.Layout.Channels <= 0 {
		return c, errors.New("invalid number of channels")
	}
	return c, nil
}

// Parameters returns the format of the stream.
func (c *codec) Parameters() *avcodec.Parameters { return &c.parameters }

// decoder converts packets to frames.
type decoder struct {
	codec
	frame  avutil.Frame
	factor float32 // The multiplier for the samples, or zero.
}

// newDecoder makes a decoder.
//
// Parameters:
//   - stream: the format of the stream.
func (f *format) newDecoder(stream *avcodec.Parameters, _ *avutil.Options) (avcodec.Decoder, error) {
	c, err := f.newCodec(stream)
	if err != nil {
		return nil, err
	}
	d := &decoder{codec: c}
	d.parameters.SampleFormat = f.sample
	if f.sample == avutil.SampleS32 {
		d.parameters.BitsPerRawSample = f.id().BitsPerSample()
	}
	if f.scaled() {
		bits := stream.BitsPerCodedSample
		if bits < 1 || bits > 24 {
			return nil, fmt.Errorf("%d bits for each sample: %w", bits, avutil.ErrInvalidData)
		}
		d.factor = 1 / float32(int(1)<<(bits-1))
	}
	return d, nil
}

// Decode makes a frame from one packet. It ignores an incomplete sample at the end.
func (d *decoder) Decode(packet *avcodec.Packet, emit func(*avutil.Frame) error) error {
	if packet == nil {
		return nil
	}
	channels := d.parameters.Layout.Channels
	count := len(packet.Data) / (channels * d.sampleSize)
	if count == 0 {
		return fmt.Errorf("packet has %d bytes, but one sample needs %d: %w", len(packet.Data), channels*d.sampleSize, avutil.ErrInvalidData)
	}
	data := packet.Data[:count*channels*d.sampleSize]

	f := &d.frame
	defer f.Release()
	f.SampleFormat, f.SampleRate, f.Layout = d.format.sample, d.parameters.SampleRate, d.parameters.Layout
	f.Samples, f.PTS, f.Duration, f.Key = count, packet.PTS, packet.Duration, true
	f.RawBits = d.parameters.BitsPerRawSample

	if packet.Buffer() != nil && d.format.sameBytes() {
		f.SetBuffer(packet.Buffer())
		f.Data = append(f.Data, data)
		return emit(f)
	}
	f.AllocateAudio()
	size := len(data) / len(f.Data)
	for p, plane := range f.Data {
		d.format.decode(plane, data[p*size:][:size])
	}
	if d.factor != 0 {
		values := avutil.View[float32](f.Data[0])
		for i := range values {
			values[i] *= d.factor
		}
	}
	return emit(f)
}

// encoder converts frames to packets.
type encoder struct{ codec }

// newEncoder makes an encoder.
//
// Parameters:
//   - frames: the format of the frames.
func (f *format) newEncoder(frames *avcodec.Parameters, _ *avutil.Options) (avcodec.Encoder, error) {
	if frames.SampleFormat != f.sample {
		return nil, fmt.Errorf("sample format %s is not possible for %s", frames.SampleFormat, f.id())
	}
	c, err := f.newCodec(frames)
	if err != nil {
		return nil, err
	}
	p := &c.parameters
	p.ID = f.id()
	p.BitsPerCodedSample = f.id().BitsPerSample()
	p.BlockAlign = p.Layout.Channels * p.BitsPerCodedSample / 8
	p.BitRate = int64(p.BlockAlign) * 8 * int64(p.SampleRate)
	return &encoder{c}, nil
}

// Encode makes a packet from one frame.
func (e *encoder) Encode(frame *avutil.Frame, emit func(*avcodec.Packet) error) error {
	if frame == nil {
		return nil
	}
	if frame.SampleFormat != e.format.sample || frame.Layout.Channels != e.parameters.Layout.Channels {
		return fmt.Errorf("change of the frame format: %w", avutil.ErrUnsupported)
	}
	var packet avcodec.Packet
	defer packet.Release()
	if frame.Buffer() != nil && e.format.sameBytes() {
		packet.SetBuffer(frame.Buffer(), frame.Data[0])
	} else {
		packet.Allocate(frame.Samples * e.parameters.BlockAlign)
		size := len(packet.Data) / len(frame.Data)
		for p, plane := range frame.Data {
			e.format.encode(packet.Data[p*size:][:size], plane)
		}
	}
	packet.SetAudioTimes(frame, 0)
	return emit(&packet)
}
