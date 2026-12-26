// Assorted DPCM codecs
// Copyright (c) 2003 The FFmpeg project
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

// Ported to Go from libavcodec/dpcm.c in FFmpeg 9.1.

// Package dpcm decodes the codecs that keep the difference between two samples. Most of them come from games. Each code selects a
// difference from a table, and the decoder adds it to the last sample.
package dpcm

import (
	"encoding/binary"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiodec"
)

// steps contains the difference for each code with 8 bits.
type steps [256]int32

// format describes a codec whose packets have one code of 8 bits for each sample.
type format struct {
	name, longName string

	header, each int                    // The number of bytes before the codes: for the packet, and for each channel.
	first        func(*decoder, []byte) // Reads the first samples from these bytes. If it is nil, they are from the last packet.
	emits        bool                   // The first samples are also in the output.

	table  func(code int) int32            // Returns the difference for a code, from 0 to 255.
	decode func(*decoder, []int16, []byte) // Decodes the codes. It is nil for a codec that only adds the differences.
}

// formats contains the codecs. Sol is not here because it has different sample formats.
var formats = []*format{
	{name: "cbd2_dpcm", longName: "DPCM Cuberoot-Delta-Exact", decode: (*decoder).exact, table: func(code int) int32 {
		n := int32(int8(code))
		return n * n * n / 64
	}},
	{name: "derf_dpcm", longName: "DPCM Xilam DERF", table: func(code int) int32 {
		return signed(derfSteps[min(code&0x7f, len(derfSteps)-1)], code)
	}},
	{name: "gremlin_dpcm", longName: "DPCM Gremlin", decode: (*decoder).gremlin, table: gremlinStep},
	{name: "interplay_dpcm", longName: "DPCM Interplay", header: 6, each: 2, first: (*decoder).littleSamples, emits: true,
		table: func(code int) int32 { return interplaySteps[code] }},
	{name: "roq_dpcm", longName: "DPCM id RoQ", header: 8, first: (*decoder).roqSamples, table: func(code int) int32 {
		return signed(int32((code&0x7f)*(code&0x7f)), code)
	}},
	{name: "sdx2_dpcm", longName: "DPCM Squareroot-Delta-Exact", decode: (*decoder).exact, table: func(code int) int32 {
		n := int32(int8(code))
		return n * max(n, -n) * 2
	}},
	{name: "wady_dpcm", longName: "DPCM Marble WADY", decode: (*decoder).wady},
	{name: "xan_dpcm", longName: "DPCM Xan", each: 2, first: (*decoder).littleSamples, decode: (*decoder).xan},
}

func init() {
	for _, f := range formats {
		audiodec.Register(audiodec.Codec{
			Name: f.name, LongName: f.longName,
			New: func(stream *avcodec.Parameters, _ *avutil.Options) (avcodec.Decoder, error) {
				d, err := newDecoder(stream, avutil.SampleS16)
				if err != nil {
					return nil, err
				}
				d.format, d.scale = f, 1
				if len(stream.Extradata) > 0 {
					d.scale = int32(stream.Extradata[0])
				}
				if f.table != nil {
					d.steps = makeSteps(f.table)
				}
				return d, nil
			},
		})
	}
}

// signed returns the difference for a code whose highest bit is the sign.
//
// Parameters:
//   - v: the absolute value of the difference.
//   - code: the code.
func signed(v int32, code int) int32 {
	if code&0x80 != 0 {
		return -v
	}
	return v
}

// makeSteps makes the table of a codec.
//
// Parameters:
//   - table: returns the difference for a code.
func makeSteps(table func(code int) int32) *steps {
	t := new(steps)
	for i := range t {
		t[i] = table(i)
	}
	return t
}

// gremlinStep returns the difference for a code of Gremlin. The differences increase with the square of the code. The lowest bit
// of the code is the sign.
//
// Parameters:
//   - code: the code.
func gremlinStep(code int) int32 {
	n := int32(code+1) / 2
	delta := int32(0)
	for i := range n {
		delta += (64 + i*(44+i)) >> 5
	}
	if code != 0 && code&1 == 0 {
		delta = -delta
	}
	return int32(int16(delta))
}

// decoder decodes a codec with one code of 8 bits for each sample.
type decoder struct {
	audiodec.Base
	*format
	steps *steps
	last  [2]int32 // The last sample of each channel.
	scale int32    // The factor for the differences of Marble WADY.
}

// newDecoder returns a decoder without a format.
//
// Parameters:
//   - stream: the format of the stream.
//   - samples: the format of the samples.
func newDecoder(stream *avcodec.Parameters, samples avutil.SampleFormat) (*decoder, error) {
	if n := stream.Layout.Channels; n < 1 || n > 2 {
		return nil, audiodec.ErrChannels
	}
	return &decoder{Base: audiodec.NewBase(stream, samples)}, nil
}

// Decode implements [avcodec.Decoder].
func (d *decoder) Decode(packet *avcodec.Packet, emit func(*avutil.Frame) error) error {
	return d.Run(packet, emit, audiodec.Whole(d.packet))
}

// Flush implements [avcodec.Decoder].
func (d *decoder) Flush() { d.last = [2]int32{} }

// packet decodes a packet.
//
// Parameters:
//   - data: the packet.
func (d *decoder) packet(data []byte) error {
	channels := d.Channels()
	data = data[:len(data)-len(data)%channels]
	start := d.header + d.each*channels
	count := len(data) - start
	if d.emits {
		count += channels
	}
	if len(data) < start || count <= 0 {
		return audiodec.ErrPacket
	}
	out := avutil.View[int16](d.NewFrame(count / channels).Data[0])
	if d.first != nil {
		d.first(d, data[:start])
	}
	if d.emits {
		for i := range channels {
			out[i] = int16(d.last[i])
		}
		out = out[channels:]
	}
	if d.decode != nil {
		d.decode(d, out, data[start:])
	} else {
		d.steps.add(out, data[start:], &d.last, channels)
	}
	return nil
}

// littleSamples reads the first sample of each channel, with 16 bits.
//
// Parameters:
//   - data: the bytes before the codes. The samples are at the end.
func (d *decoder) littleSamples(data []byte) {
	for i := range d.Channels() {
		d.last[i] = int32(int16(binary.LittleEndian.Uint16(data[d.header+2*i:])))
	}
}

// roqSamples reads the first samples of an id RoQ packet. For stereo, there is only the high byte of each sample, and the right
// channel is the first one.
//
// Parameters:
//   - data: the bytes before the codes. The samples are at the end.
func (d *decoder) roqSamples(data []byte) {
	if d.Channels() == 1 {
		d.last[0] = int32(int16(binary.LittleEndian.Uint16(data[6:])))
		return
	}
	d.last = [2]int32{int32(int8(data[7])) << 8, int32(int8(data[6])) << 8}
}

// add decodes codes: it adds the difference of each code to the last sample, and limits the result to 16 bits.
//
// Parameters:
//   - out: the output. The channels alternate.
//   - codes: the codes.
//   - last: the last sample of each channel. The function changes it.
//   - channels: the number of channels, 1 or 2.
func (t *steps) add(out []int16, codes []byte, last *[2]int32, channels int) {
	out = out[:len(codes)]
	if channels == 1 {
		v := last[0]
		for i, code := range codes {
			v = clip16(v + t[code])
			out[i] = int16(v)
		}
		last[0] = v
		return
	}
	left, right := last[0], last[1]
	for i := 0; i+1 < len(codes); i += 2 {
		left, right = clip16(left+t[codes[i]]), clip16(right+t[codes[i+1]])
		out[i], out[i+1] = int16(left), int16(right)
	}
	last[0], last[1] = left, right
}

// clip16 limits a sample to 16 bits.
//
// Parameters:
//   - v: the sample.
func clip16(v int32) int32 { return min(max(v, -1<<15), 1<<15-1) }

// exact decodes the codecs whose even codes do not use the last sample.
//
// Parameters:
//   - out: the output.
//   - codes: the codes.
func (d *decoder) exact(out []int16, codes []byte) {
	stereo := d.Channels() - 1
	for i, code := range codes {
		v := &d.last[i&stereo]
		if code&1 == 0 {
			*v = 0
		}
		*v = clip16(*v + d.steps[code])
		out[i] = int16(*v)
	}
}

// gremlin decodes the codes of Gremlin. The samples are not limited. The codec has two last samples even for mono.
//
// Parameters:
//   - out: the output.
//   - codes: the codes.
func (d *decoder) gremlin(out []int16, codes []byte) {
	for i, code := range codes {
		d.last[i&1] += d.steps[code]
		out[i] = int16(d.last[i&1])
	}
}

// wady decodes the codes of Marble WADY. A code with the highest bit set contains the sample. The limit applies only to the
// output, not to the last sample.
//
// Parameters:
//   - out: the output.
//   - codes: the codes.
func (d *decoder) wady(out []int16, codes []byte) {
	stereo := d.Channels() - 1
	for i, code := range codes {
		v := &d.last[i&stereo]
		if code&0x80 != 0 {
			*v = int32(int16(uint16(code) << 9))
		} else {
			*v += d.scale * wadySteps[code]
		}
		out[i] = int16(clip16(*v))
	}
}

// xan decodes the codes of Xan. The high six bits of a code are the difference. The low two bits change the number of bits by
// which the difference is shifted.
//
// Parameters:
//   - out: the output.
//   - codes: the codes.
func (d *decoder) xan(out []int16, codes []byte) {
	stereo := d.Channels() - 1
	shifts := [2]int32{4, 4}
	for i, code := range codes {
		v, shift := &d.last[i&stereo], &shifts[i&stereo]
		if n := int32(code & 3); n == 3 {
			*shift = min(*shift+1, 31)
		} else {
			*shift = max(*shift-2*n, 0)
		}
		*v = clip16(*v + int32(int8(code&^3))<<8>>*shift)
		out[i] = int16(*v)
	}
}
