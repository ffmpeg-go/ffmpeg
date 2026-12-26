// Dolby E decoder
// Copyright (C) 2017 foo86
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

// Ported to Go from libavcodec/dolby_e.c in FFmpeg 9.1.

// Package dolbye contains the decoder and the parser for Dolby E. Television stations use this codec to send up to 8 channels
// through a connection for two channels.
package dolbye

import (
	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/tx"
	"github.com/avsuite-go/ffmpeg/internal/audiodec"
	"github.com/avsuite-go/ffmpeg/internal/audiodsp"
)

// unityGain is the gain code that does not change the samples.
const unityGain = 960

// The values of the option channel_order.
const (
	defaultOrder = iota
	codedOrder
)

// These arrays contain the position in the frame for each channel of the packet.
var (
	order4      = []int{0, 2, 1, 3}
	order6      = []int{0, 2, 4, 1, 3, 5}
	order8      = []int{0, 2, 6, 4, 1, 3, 7, 5}
	order8Coded = []int{0, 2, 4, 6, 1, 3, 5, 7}
)

// lowFrequencyChannels contains the channel with the low frequencies for each program configuration, or -1.
var lowFrequencyChannels = [configuration]int{
	5, 5, -1, -1, -1, -1, -1, -1, -1, -1, -1, 4, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, 5, 5,
}

func init() {
	audiodec.Register(audiodec.Codec{
		Name: "dolby_e", ID: "dolby_e", LongName: "Dolby E", ChannelsFromData: true, New: newDecoder,
		Options: []string{"channel_order"},
	})
}

// decoder is the decoder for Dolby E.
type decoder struct {
	audiodec.Base
	header     header
	order      int
	tables     *tables
	transforms [len(transformSizes)][2]*tx.Transform[float32] // The second one of a pair calculates all samples.
	channels   [2][maxChannels]channel
	history    [maxChannels][overlapSamples]float32
	samples    [2 * maxCoefficients]float32 // The output of a transform.
	sum        [halfSamples + overlapSamples]float32
}

// newDecoder creates a decoder.
//
// Parameters:
//   - stream: the format of the stream.
//   - options: the options.
func newDecoder(stream *avcodec.Parameters, options *avutil.Options) (avcodec.Decoder, error) {
	d := &decoder{
		Base: audiodec.NewBase(stream, avutil.SampleNone), tables: newTables(),
		order: options.NamedInt("channel_order", defaultOrder, defaultOrder, codedOrder, map[string]int{
			"default": defaultOrder, "coded": codedOrder,
		}),
	}
	for i, size := range transformSizes {
		for j, flags := range []tx.Flags{0, tx.FullInverse} {
			var err error
			if d.transforms[i][j], err = tx.New[float32](tx.MDCT, size, true, 2, flags); err != nil {
				return nil, err
			}
		}
	}
	return d, nil
}

// Flush implements [avcodec.Flusher].
func (d *decoder) Flush() { clear(d.history[:]) }

// Decode implements [avcodec.Decoder].
func (d *decoder) Decode(packet *avcodec.Packet, emit func(*avutil.Frame) error) error {
	return d.Run(packet, emit, audiodec.Whole(d.packet))
}

// packet decodes a packet.
//
// Parameters:
//   - data: the packet.
func (d *decoder) packet(data []byte) error {
	h := &d.header
	if !h.read(data) {
		return audiodec.ErrPacket
	}
	h.setFormat(&d.Stream)
	// The parts of the packet have the data for one half of the channels and one half of the frame.
	n := h.channels / 2
	if !d.readChannels(0, 0, n) || !d.readChannels(0, n, 2*n) || !h.skipPart(h.extensionSize) ||
		!d.readChannels(1, 0, n) || !d.readChannels(1, n, 2*n) || !h.skipPart(h.meterSize) {
		return audiodec.ErrPacket
	}
	outputs := audiodec.Planes[float32](d.NewFrame(frameSamples))
	for i, position := range d.positions() {
		out := outputs[position]
		d.synthesize(&d.channels[0][i], &d.history[i], out[:halfSamples])
		d.synthesize(&d.channels[1][i], &d.history[i], out[halfSamples:])
		d.applyGain(out, h.gains[i])
	}
	return nil
}

// positions returns the position in the frame for each channel of the packet.
func (d *decoder) positions() []int {
	switch {
	case d.header.channels == 4:
		return order4
	case d.header.channels == 6:
		return order6
	case d.header.programs == 1 && d.order == defaultOrder:
		return order8
	}
	return order8Coded
}

// readChannels reads the data of some channels for a half of the frame. A channel that is not correct is silent.
// The function returns false if the packet is too short.
//
// Parameters:
//   - half: the half of the frame.
//   - first, end: the first channel and the end of the channels.
func (d *decoder) readChannels(half, first, end int) bool {
	h := &d.header
	key, ok := h.key()
	if !ok {
		return false
	}
	for i := first; i < end; i++ {
		c := &d.channels[half][i]
		c.blocks = nil
		if h.sizes[i] == 0 {
			continue
		}
		data, ok := h.part(h.sizes[i], key)
		if !ok {
			return false
		}
		isLow := i == lowFrequencyChannels[h.configuration]
		if h.revisions[i] > 1 || c.read(&data, d.tables, half, h.rateCode, isLow) != nil {
			c.blocks = nil
		}
		h.skip(h.sizes[i])
	}
	return h.skip(1)
}

// synthesize calculates the samples of a channel for a half of the frame.
//
// Parameters:
//   - c: the data of the channel.
//   - history: the end of the previous half. The function replaces it.
//   - out: the samples.
func (d *decoder) synthesize(c *channel, history *[overlapSamples]float32, out []float32) {
	clear(d.sum[:])
	position := 0
	for i := range c.blocks {
		b := &c.blocks[i]
		size := transformSizes[b.size]
		samples := d.samples[:2*size]
		d.inverse(b.layout, samples, c.coefficients[position:][:size])
		position += size
		addWindowed(d.sum[b.outOffset:][:b.length], samples[b.offset:], d.tables.windows[b.windowOffset:])
	}
	copy(out, d.sum[:halfSamples])
	for i, v := range history {
		out[i] = v + d.sum[i]
	}
	copy(history[:], d.sum[halfSamples:])
}

// inverse calculates the inverse transform of a block.
//
// Parameters:
//   - l: the layout of the block.
//   - out: the samples. There are two samples for each coefficient.
//   - in: the coefficients.
func (d *decoder) inverse(l *layout, out, in []float32) {
	half := len(in)
	switch l.phase {
	case secondHalf:
		d.transforms[l.size][0].Real(out[:half], in, 1)
		for i := range half {
			out[half+i] = out[half-1-i]
		}
	case full:
		d.transforms[l.size][1].Real(out, in, 1)
	case firstHalf:
		d.transforms[l.size][0].Real(out[half:], in, 1)
		for i := range half {
			out[i] = -out[2*half-1-i]
		}
	}
}

// addWindowed multiplies samples by a window and adds them to the output.
//
// Parameters:
//   - out: the output. Its length is the number of samples.
//   - in: the samples.
//   - window: the window.
func addWindowed(out, in, window []float32) {
	in, window = in[:len(out)], window[:len(out)]
	for i := range out {
		out[i] += float32(in[i] * window[i])
	}
}

// applyGain changes the level of a channel. The level changes linearly from the start to the end of the frame.
//
// Parameters:
//   - samples: the samples of the frame.
//   - codes: the gain codes for the start and for the end.
func (d *decoder) applyGain(samples []float32, codes [2]int) {
	first, last := d.tables.gains[codes[0]], d.tables.gains[codes[1]]
	switch {
	case codes == [2]int{unityGain, unityGain}:
	case codes[0] == codes[1]:
		audiodsp.Scale.Best(samples, samples, last)
	default:
		const step = float32(1) / (frameSamples - 1)
		first, last = first*step, last*step
		for i := range samples {
			samples[i] *= float32(first*float32(frameSamples-1-i)) + float32(last*float32(i))
		}
	}
}
