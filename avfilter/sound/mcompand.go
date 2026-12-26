// the filter mcompand, which changes the volume of each range of frequencies
// Copyright (c) 1999 Chris Bagwell
// Copyright (c) 1999 Nick Bailey
// Copyright (c) 2007 Rob Sykes <robs@users.sourceforge.net>
// Copyright (c) 2013 Paul B Mahol
// Copyright (c) 2014 Andrew Kelley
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

// Ported to Go from libavfilter/af_mcompand.c in FFmpeg 9.1.

package sound

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

// defaultBands has the parameters for five bands.
const defaultBands = "0.005,0.1 6 -47/-40,-34/-34,-17/-33 100 | 0.003,0.05 6 -47/-40,-34/-34,-17/-33 400 | " +
	"0.000625,0.0125 6 -47/-40,-34/-34,-15/-33 1600 | 0.0001,0.025 6 -47/-40,-34/-34,-31/-31,-0/-30 6400 | 0,0.025 6 -38/-31,-28/-28,-0/-25 22000"

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "mcompand", Description: "Multiband Compress or expand audio dynamic range.", Options: []string{"args"},
		Inputs: avfilter.AudioPads, Outputs: avfilter.AudioPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			m := &multibandCompand{context: c}
			for text := range strings.SplitSeq(o.String("args", defaultBands), "|") {
				band, err := parseBand(text)
				if err != nil {
					return nil, fmt.Errorf("the parameters %q for a band are not correct: %w", text, err)
				}
				m.bands = append(m.bands, band)
			}
			return m, nil
		},
	})
}

// multibandCompand changes the volume of each range of frequencies with its own function.
type multibandCompand struct {
	context         *avfilter.Context
	bands           []*compandBand
	past            int       // The number of samples for the delay.
	rest, low, high []float64 // Temporary samples.
}

// compandBand is a range of frequencies.
type compandBand struct {
	times     []float64 // The attack and the decay in seconds, for each channel.
	curve     *transferCurve
	frequency float64 // The upper limit in Hz, or 0 if there is no limit.
	delay     float64 // The time in seconds between the measurement of the volume and the change.
	volume    float64 // The volume before the first sample.

	filter   bandDivider
	channels []bandChannel
}

// bandChannel is the state of a channel in a band.
type bandChannel struct {
	envelope
	dividerState
	past     []float64 // The samples for the delay.
	position int
}

// parseBand reads the parameters of a band. There is a space between the parameters.
//
// Parameters:
//   - text: the parameters: the times, the size of the smooth corners, the points, the frequency, the delay and the volume.
func parseBand(text string) (*compandBand, error) {
	fields := strings.Fields(text)
	if len(fields) < 4 {
		return nil, errors.New("there must be a minimum of 4 parameters")
	}
	b := &compandBand{}
	// FFmpeg reads the parameter 7, the gain, but does not use it.
	numbers := [...]*float64{1: new(float64), 3: &b.frequency, 4: &b.delay, 5: &b.volume}
	for i, number := range numbers[:min(len(numbers), len(fields))] {
		if number != nil {
			var err error
			if *number, err = strconv.ParseFloat(fields[i], 64); err != nil {
				return nil, err
			}
		}
	}
	if len(fields) > 5 {
		b.volume = libm.Pow(10, b.volume/20)
	}
	list := func(r rune) bool { return r == ',' }
	for time := range strings.FieldsFuncSeq(fields[0], list) {
		v, err := parseTime(time)
		if err != nil {
			return nil, err
		}
		b.times = append(b.times, v)
	}
	if len(b.times) == 0 || len(b.times)%2 != 0 {
		return nil, errors.New("there must be two times for each channel")
	}
	var points [][2]float64
	for text := range strings.FieldsFuncSeq(fields[2], list) {
		point, err := parsePoint(text)
		if err != nil {
			return nil, err
		}
		points = append(points, point)
	}
	if len(points) == 0 {
		return nil, errors.New("there are no points")
	}
	var err error
	b.curve, err = newTransferCurve(points, *numbers[1], 0)
	return b, err
}

// Negotiate implements [avfilter.Negotiator].
func (m *multibandCompand) Negotiate() error {
	m.context.SetCommon(avfilter.Formats{SampleFormats: avfilter.NewList(avutil.SampleDoublePlanar), Layouts: avfilter.AnyLayout(), Rates: avfilter.AnyRate()})
	return nil
}

// ConfigureInput implements [avfilter.InputConfigurer].
func (m *multibandCompand) ConfigureInput(in *avfilter.Link) error {
	rate, past := float64(in.SampleRate), 0
	for _, b := range m.bands {
		past = max(past, int(b.delay*rate))
	}
	for _, b := range m.bands {
		if !(b.frequency >= 0 && b.frequency < rate/2) {
			return fmt.Errorf("the frequency %g is not between 0 and the half of the sample rate", b.frequency)
		}
		b.filter, b.channels = newBandDivider(b.frequency, rate), make([]bandChannel, in.Layout.Channels)
		for i := range b.channels {
			times := b.times[min(2*i, len(b.times)-2):] // The last times are for all remaining channels.
			b.channels[i] = bandChannel{envelope: newEnvelope(times[0], times[1], b.volume, rate), past: make([]float64, past)}
		}
	}
	return nil
}

// FilterFrame implements [avfilter.FrameFilter].
func (m *multibandCompand) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	if err := frame.MakeWritable(); err != nil {
		frame.Release()
		return err
	}
	for _, buffer := range []*[]float64{&m.rest, &m.low, &m.high} {
		if len(*buffer) < frame.Samples {
			*buffer = make([]float64, frame.Samples)
		}
	}
	for c, plane := range frame.Data {
		samples := avutil.View[float64](plane)[:frame.Samples]
		rest, low, high := m.rest[:len(samples)], m.low[:len(samples)], m.high[:len(samples)]
		copy(rest, samples)
		clear(samples)
		for _, b := range m.bands {
			channel := &b.channels[c]
			if b.frequency == 0 {
				channel.add(samples, rest, b.curve)
				break // There are no samples for the subsequent bands.
			}
			b.filter.divide(&channel.dividerState, low, high, rest)
			channel.add(samples, low, b.curve)
			rest, high = high, rest
		}
	}
	return m.context.Outputs[0].Push(frame)
}

// add changes the volume of samples and adds them to the output.
//
// Parameters:
//   - out: the output.
//   - samples: the samples.
//   - curve: the function for the volume.
func (b *bandChannel) add(out, samples []float64, curve *transferCurve) {
	for i, x := range samples {
		b.update(x)
		if len(b.past) > 0 {
			x, b.past[b.position] = b.past[b.position], x
			b.position = wrap(b.position+1, len(b.past))
		}
		out[i] += float64(x * curve.factor(b.volume))
	}
}

// bandDivider has the coefficients of a filter that divides a sound into low and high frequencies.
type bandDivider struct{ low, high, feedback [5]float64 }

// dividerState has the last 4 samples of the input and of the two outputs. The newest samples are the first ones.
type dividerState struct{ in, low, high [4]float64 }

// newBandDivider calculates the coefficients. Each filter is the square of a Butterworth filter with two poles.
//
// Parameters:
//   - frequency: the frequency in Hz between the two outputs.
//   - rate: the sample rate.
func newBandDivider(frequency, rate float64) bandDivider {
	angle := float64(2*math.Pi*frequency) / rate
	alpha, cosine := libm.Sin(angle)/(2*math.Sqrt(0.5)), libm.Cos(angle)
	// square returns the coefficients of the square of a filter.
	square := func(a, b, c float64) [5]float64 {
		a, b, c = a/(1+alpha), b/(1+alpha), c/(1+alpha)
		return [5]float64{a * a, 2 * a * b, float64(2*a*c) + float64(b*b), 2 * b * c, c * c}
	}
	return bandDivider{
		square((1-cosine)/2, 1-cosine, (1-cosine)/2), square((1+cosine)/2, -(1 + cosine), (1+cosine)/2),
		square(1+alpha, -2*cosine, 1-alpha),
	}
}

// divide calculates the two outputs.
//
// Parameters:
//   - state: the last samples of the channel.
//   - low, high: the outputs.
//   - samples: the input.
func (f *bandDivider) divide(state *dividerState, low, high, samples []float64) {
	in, oldLow, oldHigh := state.in, state.low, state.high
	low, high = low[:len(samples)], high[:len(samples)]
	for i, x := range samples {
		a, b := float64(f.low[0]*x), float64(f.high[0]*x)
		for j := range in {
			a += float64(f.low[j+1]*in[j]) - float64(f.feedback[j+1]*oldLow[j])
			b += float64(f.high[j+1]*in[j]) - float64(f.feedback[j+1]*oldHigh[j])
		}
		in = [4]float64{x, in[0], in[1], in[2]}
		oldLow = [4]float64{a, oldLow[0], oldLow[1], oldLow[2]}
		oldHigh = [4]float64{b, oldHigh[0], oldHigh[1], oldHigh[2]}
		low[i], high[i] = a, b
	}
	state.in, state.low, state.high = in, oldLow, oldHigh
}
