// GSM decoder
// Copyright (c) 2010 Reimar Döffinger <Reimar.Doeffinger@gmx.de>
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

// Ported to Go from libavcodec/gsmdec.c, libavcodec/gsmdec_template.c, libavcodec/msgsmdec.c and libavcodec/gsm_parser.c in
// FFmpeg 9.1.

// Package gsm contains the decoders and the parser for GSM 06.10, the full rate speech codec of the first digital mobile phones.
//
// A frame has 160 samples in four subframes. The excitation of a subframe is a part of the excitation before it, together with 13
// pulses that have a distance of three samples. A lattice filter with eight stages then gives it the shape of the voice.
package gsm

import (
	"fmt"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiodec"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
	"github.com/avsuite-go/ffmpeg/internal/celp"
)

const (
	frameSamples = 160
	subframe     = 40
	longestLag   = 120
	stages       = 8

	blockSize          = 33 // The size of a frame.
	microsoftSize      = 65 // The size of the two frames in a block of the Microsoft variant.
	leastMicrosoftSize = 41
)

const (
	id          = avcodec.ID("gsm")
	microsoftID = avcodec.ID("gsm_ms")
)

func init() {
	audiodec.Register(
		audiodec.Codec{Name: string(id), LongName: "GSM", ChannelsFromData: true, New: newDecoder},
		audiodec.Codec{Name: string(microsoftID), LongName: "GSM Microsoft variant", ChannelsFromData: true, New: newDecoder},
	)
	avcodec.RegisterParser(&avcodec.ParserDescriptor{
		Name: "gsm", Codecs: []avcodec.ID{id, microsoftID},
		New: func() avcodec.FrameParser { return &audiodec.BlockParser{Block: block} },
	})
}

// block returns the size of a block and its number of samples, for the parser.
//
// Parameters:
//   - stream: the format of the stream.
func block(stream *avcodec.Parameters) (size, samples int) {
	if stream.ID == id {
		return blockSize, frameSamples
	}
	if stream.BlockAlign != 0 {
		return stream.BlockAlign, 2 * frameSamples
	}
	return microsoftSize, 2 * frameSamples
}

// bitReader reads the bits of a block. The Microsoft variant has a different order of the bits.
type bitReader interface{ Bits(n int) uint32 }

// decoder implements [avcodec.Decoder].
type decoder struct {
	audiodec.Base
	state
	size int
	mode int // The index in pulseBits.
}

// state is the part that changes from frame to frame.
type state struct {
	excitation  [longestLag + frameSamples]int16 // The excitation of the last frame, and then that of this frame.
	areas, last [stages]int32                    // The logarithmic area ratios of this frame and of the last frame.
	lattice     [stages + 1]int32
	emphasis    int32
}

// newDecoder makes a decoder.
//
// Parameters:
//   - stream: the format of the stream.
func newDecoder(stream *avcodec.Parameters, _ *avutil.Options) (avcodec.Decoder, error) {
	d := &decoder{Base: audiodec.NewBase(stream, avutil.SampleS16)}
	d.Stream.Layout = avutil.Mono
	if d.Stream.SampleRate == 0 {
		d.Stream.SampleRate = 8000
	}
	d.size, d.Stream.FrameSize = block(stream)
	if stream.ID != id {
		if d.size < leastMicrosoftSize || d.size > microsoftSize || (d.size-leastMicrosoftSize)%3 != 0 {
			return nil, fmt.Errorf("invalid block size %d: %w", d.size, avutil.ErrInvalidData)
		}
		d.mode = (microsoftSize - d.size) / 3
	}
	return d, nil
}

// Flush implements [avcodec.Flusher].
func (d *decoder) Flush() { d.state = state{} }

// Decode implements [avcodec.Decoder].
func (d *decoder) Decode(packet *avcodec.Packet, emit func(*avutil.Frame) error) error {
	return d.Run(packet, emit, d.frame)
}

// frame implements [audiodec.FrameFunc].
func (d *decoder) frame(data []byte) (int, error) {
	if len(data) < d.size {
		return 0, audiodec.ErrPacket
	}
	samples := audiodec.Planes[int16](d.NewFrame(d.Stream.FrameSize))[0]
	if d.Stream.ID == id {
		r := bitio.NewReader(data)
		r.Skip(4) // These bits are always 0xd.
		d.decode(samples, &r)
	} else {
		r := bitio.NewLittleReader(data)
		d.decode(samples[:frameSamples], &r)
		d.decode(samples[frameSamples:], &r)
	}
	return d.size, nil
}

// decode decodes one frame.
//
// Parameters:
//   - dst: the samples.
//   - r: the bits.
func (d *decoder) decode(dst []int16, r bitReader) {
	for i, a := range &areaCodes {
		d.areas[i] = multiply(int32(r.Bits(a.bits)<<10)-a.offset, a.factor) * 2
	}
	for i := range 4 {
		d.excite(longestLag+i*subframe, r, &pulseBits[d.mode][i])
	}
	copy(d.excitation[:longestLag], d.excitation[frameSamples:])
	d.synthesize(dst, d.excitation[longestLag:])
	d.last = d.areas
	for i, v := range dst {
		d.emphasis = int32(celp.ClipInt16(int32(v) + multiply(d.emphasis, 28180)))
		dst[i] = celp.ClipInt16(d.emphasis*2) &^ 7
	}
}

// excite makes the excitation of one subframe.
//
// Parameters:
//   - at: the position of the subframe.
//   - r: the bits.
//   - sizes: the number of bits for each pulse.
func (d *decoder) excite(at int, r bitReader, sizes *[13]uint8) {
	lag := min(max(int(r.Bits(7)), subframe), longestLag)
	gain := gains[r.Bits(2)]
	dst := d.excitation[at : at+subframe]
	for i, v := range d.excitation[at-lag : at-lag+subframe] {
		dst[i] = int16(multiply(gain, int32(v)))
	}
	offset := int(r.Bits(2))
	levels := &pulseLevels[r.Bits(6)]
	for i, size := range sizes {
		dst[offset+3*i] += levels[levelIndexes[size][r.Bits(int(size))]]
	}
}

// synthesize applies the lattice filter to the excitation.
//
// Parameters:
//   - dst: the samples.
//   - excitation: the excitation.
func (d *decoder) synthesize(dst, excitation []int16) {
	// The filter changes in three steps from that of the last frame to that of this frame.
	start := 0
	for step, end := range [4]int{13, 27, 40, frameSamples} {
		var reflection [stages]int32
		for i := range reflection {
			last, area := d.last[i], d.areas[i]
			switch step {
			case 0:
				area = last>>2 + last>>1 + area>>2
			case 1:
				area = last>>1 + area>>1
			case 2:
				area = last>>2 + area>>1 + area>>2
			}
			reflection[i] = fromArea(area)
		}
		v := &d.lattice
		for i, s := range excitation[start:end] {
			sum := int32(s)
			for k := stages - 1; k >= 0; k-- {
				sum -= multiply(reflection[k], v[k])
				v[k+1] = v[k] + multiply(reflection[k], sum)
			}
			v[0] = sum
			dst[start+i] = int16(sum)
		}
		start = end
	}
}

// multiply returns the rounded product of two numbers with 15 bits after the point.
//
// Parameters:
//   - a, b: the numbers.
func multiply(a, b int32) int32 { return (a*b + 1<<14) >> 15 }

// fromArea converts a logarithmic area ratio to a reflection coefficient.
//
// Parameters:
//   - area: the logarithmic area ratio.
func fromArea(area int32) int32 {
	size := max(area, -area)
	switch {
	case size < 11059:
		size <<= 1
	case size < 20070:
		size += 11059
	default:
		size = size>>2 + 26112
	}
	if area < 0 {
		return -size
	}
	return size
}
