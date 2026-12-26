// The sources hilbert and afdelaysrc, which send the coefficients of filters.
// Copyright (c) 2018-2023 Paul B Mahol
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

// Ported to Go from libavfilter/asrc_hilbert.c and libavfilter/asrc_afdelaysrc.c in FFmpeg 9.1.

package source

import (
	"fmt"
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/libm"
	"github.com/avsuite-go/ffmpeg/internal/window"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "hilbert", Description: "Generate a Hilbert transform FIR coefficients.",
		Options: []string{"sample_rate", "taps", "nb_samples", "win_func"},
		Aliases: map[string]string{"r": "sample_rate", "t": "taps", "n": "nb_samples", "w": "win_func"},
		Outputs: avfilter.AudioPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			taps := o.Int("taps", 22051, 11, math.MaxUint16)
			if taps%2 == 0 {
				return nil, fmt.Errorf("the number of taps %d must be odd", taps)
			}
			shape := window.Function(o.NamedInt("win_func", int(window.Blackman), 0, int(window.Kaiser), window.Names))
			return newCoefficients(c, o, avutil.SampleFloat, avutil.DefaultLayout(1), hilbertTransform(taps, shape)), nil
		},
	})
	avfilter.Register(&avfilter.Descriptor{
		Name: "afdelaysrc", Description: "Generate a Fractional delay FIR coefficients.",
		Options: []string{"delay", "sample_rate", "nb_samples", "taps", "channel_layout"},
		Aliases: map[string]string{"d": "delay", "r": "sample_rate", "n": "nb_samples", "t": "taps", "c": "channel_layout"},
		Outputs: avfilter.AudioPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			delay, taps := o.Float("delay", 0, 0, math.MaxInt16), o.Int("taps", 0, 0, 32768)
			if taps == 0 {
				taps = int(float64(delay*8) + 1)
			}
			layout := avutil.Option(o, "channel_layout", avutil.Stereo, avutil.ParseLayout)
			return newCoefficients(c, o, avutil.SampleFloatPlanar, layout, fractionalDelay(taps, delay)), nil
		},
	})
}

// coefficients is a source that sends a list of numbers as sound. All channels are the same.
type coefficients struct {
	tone
	format  avutil.SampleFormat
	layout  avutil.ChannelLayout
	samples int
	values  []float32
}

// newCoefficients makes a source with the options sample_rate and nb_samples.
//
// Parameters:
//   - c: the filter.
//   - o: the options.
//   - format, layout: the properties of the sound. Each channel must have its own plane.
//   - values: the numbers.
func newCoefficients(c *avfilter.Context, o *avutil.Options, format avutil.SampleFormat, layout avutil.ChannelLayout, values []float32) *coefficients {
	t := newTone(c, o.Int("sample_rate", 44100, 1, math.MaxInt32), -1)
	t.left = int64(len(values))
	return &coefficients{tone: t, format: format, layout: layout, samples: o.Int("nb_samples", 1024, 1, math.MaxInt32), values: values}
}

// Negotiate implements [avfilter.Negotiator].
func (c *coefficients) Negotiate() error {
	c.context.SetCommon(avfilter.Formats{
		SampleFormats: avfilter.NewList(c.format), Rates: avfilter.NewList(c.rate), Layouts: avfilter.NewList(c.layout),
	})
	return nil
}

// Activate implements [avfilter.Activator].
func (c *coefficients) Activate() error {
	out := c.context.Outputs[0]
	if !out.Wanted() {
		return avfilter.ErrNotReady
	}
	frame := c.next(c.samples)
	if frame == nil {
		return nil
	}
	for _, plane := range frame.Data {
		copy(avutil.View[float32](plane)[:frame.Samples], c.values[frame.PTS:])
	}
	return out.Push(frame)
}

// hilbertTransform returns the coefficients of a filter that changes the phase of all frequencies by 90 degrees.
//
// Parameters:
//   - taps: the number of coefficients.
//   - shape: the window function.
func hilbertTransform(taps int, shape window.Function) []float32 {
	values := window.New(shape, taps)
	for i := range values {
		if k := i - taps/2; k&1 != 0 {
			angle := float32(math.Pi * float64(k))
			values[i] *= (1 - libm.Cos32(angle)) / angle
		} else {
			values[i] = 0
		}
	}
	return values
}

// fractionalDelay returns the coefficients of a filter that delays a sound.
//
// Parameters:
//   - taps: the number of coefficients.
//   - delay: the delay in samples.
func fractionalDelay(taps int, delay float64) []float32 {
	values := make([]float32, taps)
	for i := range values {
		x := float64(i) - delay
		shape := float32(cardinalSine(float32(x)) * libm.Cos32(float32(float64(math.Pi*x)/float64(taps))))
		values[i] = shape / cardinalSine(float32(x/float64(taps)))
	}
	return values
}

// cardinalSine returns sin(pi*x)/(pi*x).
//
// Parameters:
//   - x: the number.
func cardinalSine(x float32) float32 {
	if x == 0 {
		return 1
	}
	angle := float64(math.Pi * float64(x))
	return float32(float64(libm.Sin32(float32(angle))) / angle)
}
