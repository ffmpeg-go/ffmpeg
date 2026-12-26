// ADPCM encoders
// Copyright (c) 2001-2003 The FFmpeg project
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

// Ported to Go from libavcodec/adpcmenc.c in FFmpeg 9.1.

package adpcm

import (
	"errors"
	"fmt"
	"math"
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/adpcm"
)

// encoding describes an encoder.
type encoding struct {
	name, longName string

	planar    bool  // The input has a plane for each channel.
	monoOnly  bool  // The encoder accepts only one channel.
	rates     []int // The sample rates. If it is empty, the encoder accepts all values.
	smallLast bool  // The last packet can be smaller. Otherwise, silence fills it.
	hasSize   bool  // The encoder has the option "block_size".
	anySize   bool  // The size of a block can be different from a power of two.
	hasSearch bool  // The encoder supports the option "trellis".

	// setup sets the size of the frames and the format of the packets.
	setup func(e *encoder, p *avcodec.Parameters, channels int)
	// encode adds the contents of a packet to out.
	encode func(e *encoder, out []byte) []byte
}

func init() {
	for i := range encodings {
		c := &encodings[i]
		d := &avcodec.EncoderDescriptor{
			Descriptor: avcodec.Descriptor{
				Name: c.name, LongName: c.longName, ID: avcodec.ID(c.name), Type: avcodec.Audio, Options: []string{"b", "trellis"},
			},

			SampleFormats: []avutil.SampleFormat{avutil.SampleS16}, SampleRates: c.rates,
			Layouts: []avutil.ChannelLayout{avutil.DefaultLayout(1), avutil.DefaultLayout(2)}, SmallLastFrame: c.smallLast,
			New: c.newEncoder,
		}
		if c.planar {
			d.SampleFormats[0] = avutil.SampleS16Planar
		}
		if c.monoOnly {
			d.Layouts = d.Layouts[:1]
		}
		if c.hasSize {
			d.Options = append(d.Options, "block_size")
		}
		avcodec.RegisterEncoder(d)
	}
}

// encoder converts frames to packets.
type encoder struct {
	parameters avcodec.Parameters
	*encoding
	blockSize int
	states    [2]adpcm.State
	search    *search // It is nil if the encoder uses only the best code for each sample.

	samples adpcm.Tracks // The samples of the present frame.
	codes   [2][]uint8   // The codes of the present frame.
	mixed   [2][]int16   // Memory to separate the channels.
	buffer  []byte
}

// newEncoder makes an encoder.
//
// Parameters:
//   - frames: the format of the frames.
//   - options: the options of the encoder.
func (c *encoding) newEncoder(frames *avcodec.Parameters, options *avutil.Options) (avcodec.Encoder, error) {
	e := &encoder{parameters: *frames, encoding: c, blockSize: 1024}
	if c.hasSize {
		e.blockSize = options.Int("block_size", e.blockSize, 32, 8192)
		if e.blockSize&(e.blockSize-1) != 0 && !c.anySize {
			return nil, errors.New("block size must be power of 2")
		}
	}
	var err error
	if e.search, err = newSearch(options, c.hasSearch); err != nil {
		return nil, err
	}
	p := &e.parameters
	p.ID, p.Tag, p.BitsPerCodedSample = avcodec.ID(c.name), 0, avcodec.ID(c.name).BitsPerSample()
	p.BitRate = int64(options.Int("b", 128_000, 0, math.MaxInt64)) // It has no effect, but some formats contain it.
	c.setup(e, p, frames.Layout.Channels)
	e.samples = make(adpcm.Tracks, frames.Layout.Channels)
	return e, nil
}

// Parameters returns the format of the packets.
func (e *encoder) Parameters() *avcodec.Parameters { return &e.parameters }

// Encode makes a packet from one frame.
func (e *encoder) Encode(frame *avutil.Frame, emit func(*avcodec.Packet) error) error {
	if frame == nil {
		return nil
	}
	e.separate(frame)
	size := e.parameters.BlockAlign
	if e.smallLast {
		size = (frame.Samples*len(e.samples) + 1) / 2
	}
	e.buffer = e.encode(e, slices.Grow(e.buffer[:0], size))
	var packet avcodec.Packet
	defer packet.Release()
	packet.Allocate(size)
	clear(packet.Data[copy(packet.Data, e.buffer):])
	packet.SetAudioTimes(frame, 0)
	return emit(&packet)
}

// separate gets the samples of each channel.
//
// Parameters:
//   - f: the frame.
func (e *encoder) separate(f *avutil.Frame) {
	if e.planar || len(e.samples) == 1 {
		for c := range e.samples {
			e.samples[c] = avutil.View[int16](f.Data[c])[:f.Samples]
		}
		return
	}
	for c := range e.samples {
		e.mixed[c] = slices.Grow(e.mixed[c][:0], f.Samples)[:f.Samples]
		e.samples[c] = e.mixed[c]
	}
	src, left, right := avutil.View[int16](f.Data[0]), e.samples[0], e.samples[1]
	for i := range left {
		left[i], right[i] = src[2*i], src[2*i+1]
	}
}

// quantize finds the codes for the samples of all channels.
//
// Parameters:
//   - first: the position of the first sample.
//   - count: the number of samples.
//   - best: finds the best code for one sample.
//   - expand: gives the possible codes to the trellis search. It is nil if the encoder does not support it.
func (e *encoder) quantize(first, count int, best func(s *adpcm.State, sample int) uint8, expand expander) {
	if e.search != nil {
		e.search.expand = expand
	}
	for c, samples := range e.samples {
		samples, s := samples[first:][:count], &e.states[c]
		codes := slices.Grow(e.codes[c][:0], count)[:count]
		if e.codes[c] = codes; e.search != nil {
			*s = e.search.trellis.Run(e.search, *s, samples, codes)
			continue
		}
		for i, sample := range samples {
			codes[i] = best(s, int(sample))
		}
	}
}

// These are the values for the parameter highFirst of [encoder.pack].
const (
	lowFirst  = false
	highFirst = true
)

// pack writes two codes in each byte.
//
// Parameters:
//   - out: the packet before the codes.
//   - run: the number of successive codes from one channel. After them, the codes of the next channel follow.
//   - highFirst: true if the first code is in the high bits.
func (e *encoder) pack(out []byte, run int, highFirst bool) []byte {
	first, second := 0, 4
	if highFirst {
		first, second = 4, 0
	}
	count := len(e.codes[0])
	if run == 1 && len(e.samples) == 2 {
		right := e.codes[1][:count]
		for i, code := range e.codes[0] {
			out = append(out, code<<first|right[i]<<second)
		}
		return out
	}
	for start := 0; start < count; start += max(run, 2) {
		for c := range e.samples {
			codes := e.codes[c][start:min(start+max(run, 2), count)]
			for i := 0; i+1 < len(codes); i += 2 {
				out = append(out, codes[i]<<first|codes[i+1]<<second)
			}
			if len(codes)&1 != 0 {
				out = append(out, codes[len(codes)-1]<<first)
			}
		}
	}
	return out
}

// halves is a function for [encoding.setup]. A block has only codes, and two samples in each byte.
func halves(e *encoder, p *avcodec.Parameters, channels int) {
	p.FrameSize, p.BlockAlign = e.blockSize*2/channels, e.blockSize
}

// setBitRate calculates the bit rate from the size of the packets.
//
// Parameters:
//   - p: the format of the packets.
func setBitRate(p *avcodec.Parameters) {
	p.BitsPerCodedSample = 4
	p.BitRate = int64(p.BlockAlign) * 8 * int64(p.SampleRate) / int64(p.FrameSize)
}

// codesOnly returns a function for [encoding.encode]. The packet has only codes, and the state continues from the packet before.
//
// Parameters:
//   - even: true to ignore the last sample if the number of samples is odd.
//   - run, highFirst: refer to [encoder.pack].
//   - best, expand: refer to [encoder.quantize].
func codesOnly(even bool, run int, highFirst bool, best func(s *adpcm.State, sample int) uint8, expand expander) func(*encoder, []byte) []byte {
	return func(e *encoder, out []byte) []byte {
		count := len(e.samples[0])
		if even {
			count &^= 1
		}
		e.quantize(0, count, best, expand)
		return e.pack(out, run, highFirst)
	}
}

// newSearch reads the option "trellis". The result is nil if the option is zero.
//
// Parameters:
//   - options: the options of the encoder.
//   - isSupported: false to accept only zero.
func newSearch(options *avutil.Options, isSupported bool) (*search, error) {
	level := options.Int("trellis", 0, math.MinInt32, math.MaxInt32)
	switch {
	case level == 0:
		return nil, nil
	case level < 0 || level > adpcm.MaxTrellis:
		return nil, fmt.Errorf("invalid trellis size: %d", level)
	case !isSupported:
		return nil, errors.New("trellis not supported")
	}
	s := &search{trellis: adpcm.NewTrellis[adpcm.State](level), seen: make([]uint32, 1<<16)}
	s.trellis.Limit, s.trellis.ReplaceEqual = 1<<28, true
	return s, nil
}
