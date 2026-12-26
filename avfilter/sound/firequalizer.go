// the filter firequalizer, an equalizer with an expression for the gains
// Copyright (c) 2016 Muhammad Faiz <mfcc64@gmail.com>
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

// Ported to Go from libavfilter/af_firequalizer.c in FFmpeg 9.1.

package sound

import (
	"errors"
	"io"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/tx"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

// These are the limits for the length of the transforms in the filter firequalizer.
const (
	equalizerLeastSize = 1 << 4
	equalizerMostSize  = 1 << 16
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "firequalizer", Description: "Finite Impulse Response Equalizer.",
		Options: []string{
			"gain", "gain_entry", "delay", "accuracy", "wfunc", "fixed", "multi", "zero_phase", "scale", "dumpfile", "dumpscale", "fft2", "min_phase",
		},
		Inputs: avfilter.AudioPads, Outputs: avfilter.AudioPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			o.Bool("fft2", false) // In FFmpeg, this option makes the calculation faster. It does not change the sound.
			scales := map[string]int{"linlin": 0, "linlog": 1, "loglin": 2, "loglog": 3}
			return &impulseEqualizer{
				context: c, delay: o.Float("delay", 0.01, 0, 1e10), fixed: o.Bool("fixed", false),
				next: avutil.NoTimestamp,
				design: equalizerDesign{
					context: c, gain: o.String("gain", "gain_interpolate(f)"), entries: o.String("gain_entry", ""),
					accuracy: o.Float("accuracy", 5, 0, 1e10), multiple: o.Bool("multi", false), minimumPhase: o.Bool("min_phase", false),
					zeroPhase: o.Bool("zero_phase", false),
					window: o.NamedInt("wfunc", 1, 0, len(equalizerWindows), map[string]int{
						"rectangular": 0, "hann": 1, "hamming": 2, "blackman": 3, "nuttall3": 4, "mnuttall3": 5, "nuttall": 6, "bnuttall": 7,
						"bharris": 8, "tukey": 9,
					}),
					scale: gainScale(o.NamedInt("scale", 1, 0, 3, scales)), reportScale: gainScale(o.NamedInt("dumpscale", 1, 0, 3, scales)),
					report: o.String("dumpfile", ""),
				},
			}, nil
		},
	})
}

// impulseEqualizer changes the gains of frequencies with an impulse response. An expression gives the gains.
type impulseEqualizer struct {
	context          *avfilter.Context
	design           equalizerDesign
	delay            float64 // The delay in seconds, which is half the length of the impulse response.
	fixed            bool    // All frames have the maximum number of samples for a transform.
	lead             int     // The number of zeros before the sound in each transform.
	most             int     // The maximum number of samples for a transform.
	left             int     // The number of samples after the end of the input.
	longest          int     // The largest number of samples in a frame.
	forward, inverse *tx.Transform[float32]
	channels         []equalizerOverlap
	spectrum         []tx.Complex[float32]
	product          []tx.Complex[float32]
	next             int64 // The time after the last frame.
}

// equalizerOverlap has the state of a channel.
type equalizerOverlap struct {
	response []tx.Complex[float32] // The spectrum of the impulse response.
	last     []float32             // The output of the last transform.
	current  []float32
	used     int // The number of samples of the last output that are complete.
}

// Negotiate implements [avfilter.Negotiator].
func (e *impulseEqualizer) Negotiate() error {
	e.context.SetCommon(avfilter.Formats{SampleFormats: avfilter.NewList(avutil.SampleFloatPlanar)})
	return nil
}

// ConfigureInput implements [avfilter.InputConfigurer].
func (e *impulseEqualizer) ConfigureInput(in *avfilter.Link) (err error) {
	delay := float64(in.SampleRate) * e.delay
	if delay >= equalizerMostSize {
		return errors.New("the delay is too large")
	}
	length, size := max(2*int(delay)+1, 3), equalizerLeastSize
	for ; 2*(size-length+1) < length; size *= 2 {
		if size == equalizerMostSize {
			return errors.New("the delay is too large")
		}
	}
	e.most, e.left = size-length+1, length-1
	if !e.design.minimumPhase {
		e.lead = length / 2
	}
	if e.forward, err = tx.New[float32](tx.RDFT, size, false, 1, 0); err != nil {
		return err
	}
	if e.inverse, err = tx.New[float32](tx.RDFT, size, true, 0.5, 0); err != nil {
		return err
	}
	e.spectrum, e.product = make([]tx.Complex[float32], size/2+1), make([]tx.Complex[float32], size/2+1)
	responses, err := e.design.responses(length, size, e.forward)
	if err != nil {
		return err
	}
	e.channels = make([]equalizerOverlap, in.Layout.Channels)
	for i := range e.channels {
		e.channels[i] = equalizerOverlap{response: responses[min(i, len(responses)-1)], last: make([]float32, size), current: make([]float32, size)}
	}
	if e.fixed {
		in.MinSamples, in.MaxSamples = e.most, e.most
	}
	return nil
}

// FilterFrame implements [avfilter.FrameFilter].
func (e *impulseEqualizer) FilterFrame(in *avfilter.Link, frame *avutil.Frame) error {
	if err := frame.MakeWritable(); err != nil {
		frame.Release()
		return err
	}
	eachChannel(frame, func(c int, samples []float32, _ int) {
		for len(samples) > 2*e.most {
			e.filter(&e.channels[c], samples[:e.most])
			samples = samples[e.most:]
		}
		if len(samples) > e.most {
			half := len(samples) / 2
			e.filter(&e.channels[c], samples[:half])
			samples = samples[half:]
		}
		e.filter(&e.channels[c], samples)
	})
	e.longest = max(e.longest, frame.Samples)
	if e.next = avutil.NoTimestamp; frame.PTS != avutil.NoTimestamp {
		unit := avutil.Rational{Num: 1, Den: in.SampleRate}
		e.next = frame.PTS + avutil.RescaleTime(int64(frame.Samples), unit, in.TimeBase)
		if e.design.zeroPhase {
			frame.PTS -= avutil.RescaleTime(int64(e.lead), unit, in.TimeBase)
		}
	}
	return e.context.Outputs[0].Push(frame)
}

// RequestFrame implements [avfilter.Requester]. After the end of the input, it sends the samples that remain.
func (e *impulseEqualizer) RequestFrame(out *avfilter.Link) error {
	in := e.context.Inputs[0]
	err := in.RequestFrame()
	if err != io.EOF || e.left == 0 || e.longest == 0 {
		return err
	}
	frame := out.NewAudioFrame(min(e.left, e.longest))
	for _, plane := range frame.Data {
		clear(plane)
	}
	frame.PTS = e.next
	e.left -= frame.Samples
	return e.FilterFrame(in, frame)
}

// filter changes samples of a channel.
//
// Parameters:
//   - channel: the state of the channel.
//   - samples: the samples. The number of samples must not be larger than most.
func (e *impulseEqualizer) filter(channel *equalizerOverlap, samples []float32) {
	block := channel.current
	clear(block[:e.lead])
	clear(block[e.lead+copy(block[e.lead:], samples):])
	e.forward.Real(tx.FromComplex(e.spectrum), block, 1)
	clear(e.product)
	tx.AddProducts(e.product, channel.response, e.spectrum)
	e.inverse.Real(block, tx.FromComplex(e.product), 1)
	for i, v := range channel.last[channel.used:] {
		block[i] += v
	}
	copy(samples, block)
	channel.used = len(samples)
	channel.last, channel.current = block, channel.last
}

// gainScale tells which values of an equalizer are logarithmic.
type gainScale int

// frequency converts a frequency in Hz.
//
// Parameters:
//   - f: the frequency.
func (s gainScale) frequency(f float64) float64 {
	if s&2 != 0 {
		return libm.Log2(0.05 * f)
	}
	return f
}

// logarithmicGain tells if the gains are in dB.
func (s gainScale) logarithmicGain() bool { return s&1 != 0 }
