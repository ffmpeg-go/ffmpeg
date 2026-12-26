// Copyright (C) 2008-2012 Alexander E. Patrakov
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

// Ported to Go from libavcodec/dcaenc.c in FFmpeg 9.1.

package dca

import (
	"fmt"
	"math"
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// These are the dimensions of the frames of the encoder. A frame has one subframe.
const (
	encoderSamples = encoderBlocks * coreSubbands // The number of samples of one channel.
	encoderBlocks  = subframeParts * subbandBlock // The number of samples in one subband.
	subframeParts  = 2                            // The number of parts of a subframe.
	encoderHistory = 512                          // The number of samples before the frame that the filters use.
	lowRatio       = 64                           // The number of samples for each sample of the low-frequency channel.
	lowSampleCount = encoderSamples / lowRatio    // The number of samples of the low-frequency channel.
	largestEncoded = 16384                        // The maximum number of bytes.
)

func init() {
	avcodec.RegisterEncoder(&avcodec.EncoderDescriptor{
		Descriptor: avcodec.Descriptor{
			Name: "dca", LongName: "DCA (DTS Coherent Acoustics)", Type: avcodec.Audio, ID: avcodec.DTS,
			Options: []string{"b", "dca_adpcm", "strict"}, Experimental: true,
		},
		SampleFormats: []avutil.SampleFormat{avutil.SampleS32},
		SampleRates:   slices.Collect(encoderRates),
		Layouts:       encoderLayouts,
		New:           newEncoder,
	})
}

// encoderRates gives the sample rates of the encoder in the order of the header codes.
//
// Parameters:
//   - yield: the receiver.
func encoderRates(yield func(int) bool) {
	for _, rate := range SampleRates {
		if rate > 0 && rate <= 48000 && !yield(rate) {
			return
		}
	}
}

// encoderLayouts contains the layouts of the encoder.
var encoderLayouts = func() (layouts []avutil.ChannelLayout) {
	for _, name := range []string{"mono", "stereo", "quad(side)", "5.0(side)", "5.1(side)"} {
		layout, _ := avutil.ParseLayout(name) // The names are correct.
		layouts = append(layouts, layout)
	}
	return layouts
}()

// arrangement tells how the channels of a layout are in a stream.
type arrangement struct {
	mode     uint8   // The code of the audio mode.
	channels []uint8 // The indexes of the input channels, in the order of the stream.
	low      int     // The index of the low-frequency channel, or a negative number.
}

// arrangements contains the arrangement for each number of channels.
var arrangements = map[int]arrangement{
	1: {0, []uint8{0}, -1},
	2: {2, []uint8{0, 1}, -1},
	4: {8, []uint8{0, 1, 2, 3}, -1},
	5: {9, []uint8{2, 0, 1, 3, 4}, -1},
	6: {9, []uint8{2, 0, 1, 4, 5}, 3},
}

// encoder converts frames to core frames with a constant size.
type encoder struct {
	arrangement
	parameters avcodec.Parameters
	size       int // The number of bytes of a packet.
	rateCode   int // The code of the sample rate in the header.
	bitRate    int // The code of the bit rate in the header.
	predicts   bool
	steps      *[32]int32 // The step sizes of the quantizers.

	ear      *earModel
	masking  [coreSubbands]int32 // The largest level of the noise in each subband that a person cannot hear, in centibels.
	channels []encoderChannel
	low      lowChannel
	noise    int32 // The level of the noise relative to masking, in centibels.
}

// encoderSignal contains the samples of one input channel. The first samples are the last ones of the frame before.
type encoderSignal [encoderHistory + encoderSamples]int32

// add removes the oldest frame and adds a new one.
//
// Parameters:
//   - samples: the samples of all channels.
//   - first: the index of the first sample.
//   - stride: the number of channels.
func (s *encoderSignal) add(samples []int32, first, stride int) {
	copy(s[:encoderHistory], s[encoderSamples:])
	for i := range encoderSamples {
		s[encoderHistory+i] = samples[first+i*stride]
	}
}

// encoderChannel is a channel with the full bandwidth.
type encoderChannel struct {
	signal   encoderSignal
	subbands [coreSubbands]encoderSubband

	allocationBook int                     // The codebook for the quantizers. The value 6 is for no codebook.
	selectors      [len(selectorBooks)]int // The codebook for each quantizer. The value after the last book is for no codebook.
}

// lowChannel is the low-frequency channel.
type lowChannel struct {
	signal  encoderSignal
	samples [lowSampleCount]int32
}

// newEncoder makes an encoder.
//
// Parameters:
//   - frames: the format of the frames.
//   - options: the options b (the bit rate) and dca_adpcm (use predictors for the subbands).
func newEncoder(frames *avcodec.Parameters, options *avutil.Options) (avcodec.Encoder, error) {
	const usualRate, leastRate, mostRate = 1411200, 32000, 3840000
	bitRate := int64(options.Int("b", usualRate, 0, math.MaxInt32))
	e := &encoder{parameters: *frames, predicts: options.Bool("dca_adpcm", false), noise: silence}
	var found bool
	if e.arrangement, found = arrangements[frames.Layout.Channels]; !found {
		return nil, fmt.Errorf("the channel layout %v is not possible: %w", frames.Layout, avutil.ErrUnsupported)
	}
	if e.rateCode = slices.Index(SampleRates[:], frames.SampleRate); e.rateCode <= 0 || frames.SampleRate > 48000 {
		return nil, fmt.Errorf("the sample rate %d is not possible: %w", frames.SampleRate, avutil.ErrUnsupported)
	}
	if bitRate < leastRate || bitRate > mostRate {
		return nil, fmt.Errorf("the bit rate %d is not possible. It must be %d to %d", bitRate, leastRate, mostRate)
	}
	for bitRates[e.bitRate] < bitRate {
		e.bitRate++
	}
	rate := int64(frames.SampleRate)
	bits := int((bitRate*encoderSamples+rate-1)/rate+31) &^ 31
	if e.steps = &lossySteps; e.bitRate == 3 {
		e.steps = &losslessSteps // As in FFmpeg. In the decoder, 3 is a bit rate, but here it is a code.
	}
	least := e.fixedBits() + len(e.arrangement.channels)*(160+coreSubbands*28)
	if bits < least || bits > largestEncoded*8 {
		return nil, fmt.Errorf("the bit rate %d is not possible with %d channels and %d Hz", bitRate, frames.Layout.Channels, rate)
	}
	e.size = bits / 8

	e.ear = newEarModel(frames.SampleRate)
	e.channels = make([]encoderChannel, len(e.arrangement.channels))
	p := &e.parameters
	p.ID, p.Tag, p.BitRate, p.FrameSize, p.InitialPadding = avcodec.DTS, 0, bitRate, encoderSamples, 0
	return e, nil
}

// Parameters implements [avcodec.Encoder].
func (e *encoder) Parameters() *avcodec.Parameters { return &e.parameters }

// Encode implements [avcodec.Encoder].
func (e *encoder) Encode(frame *avutil.Frame, emit func(*avcodec.Packet) error) error {
	if frame == nil {
		return nil // Each frame gives one packet.
	}
	samples, stride := avutil.View[int32](frame.Data[0]), e.parameters.Layout.Channels
	for i := range e.channels {
		ch := &e.channels[i]
		ch.signal.add(samples, int(e.arrangement.channels[i]), stride)
		ch.split()
	}
	if e.hasLow() {
		e.low.signal.add(samples, e.arrangement.low, stride)
		e.low.reduce()
	}
	e.calculateMasking()
	e.eachSubband(func(s *encoderSubband) { s.start(e.predicts) })
	e.allocate(true)
	if e.predicts {
		e.eachSubband((*encoderSubband).keepHistory)
	}

	var packet avcodec.Packet
	defer packet.Release()
	packet.Allocate(e.size)
	w := bitio.NewWriter(packet.Data[:0])
	e.write(&w)
	clear(packet.Data[len(w.Bytes()):]) // The writer uses the memory of the packet because the frame is not longer.
	packet.SetAudioTimes(frame, 0)
	return emit(&packet)
}

// eachSubband calls a function for each subband of all channels with the full bandwidth.
//
// Parameters:
//   - f: the function.
func (e *encoder) eachSubband(f func(*encoderSubband)) {
	for i := range e.channels {
		for b := range e.channels[i].subbands {
			f(&e.channels[i].subbands[b])
		}
	}
}

// hasLow tells if there is a low-frequency channel.
func (e *encoder) hasLow() bool { return e.arrangement.low >= 0 }
