// sine wave source and silence source
// Copyright (c) 2013 Nicolas George
// Copyright 2010 S.N. Hemanth Meenakshisundaram <smeenaks ucsd edu>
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

// Ported to Go from libavfilter/asrc_sine.c and libavfilter/asrc_anullsrc.c in FFmpeg 9.1.

package source

import (
	"io"
	"math"
	"strings"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/eval"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "sine", Description: "Generate sine wave audio signal.",
		Options: []string{"frequency", "beep_factor", "sample_rate", "duration", "samples_per_frame"},
		Aliases: map[string]string{"f": "frequency", "b": "beep_factor", "r": "sample_rate", "d": "duration"},
		Outputs: avfilter.AudioPads, New: newSine,
	})
	avfilter.Register(&avfilter.Descriptor{
		Name: "anullsrc", Description: "Null audio source, return empty audio frames.",
		Options: []string{"channel_layout", "sample_rate", "nb_samples", "duration"},
		Aliases: map[string]string{"cl": "channel_layout", "r": "sample_rate", "n": "nb_samples", "d": "duration"},
		Outputs: avfilter.AudioPads, New: newSilence,
	})
}

// tone sends audio frames with a constant sample rate. The sources of this package embed it.
type tone struct {
	context *avfilter.Context
	rate    int
	left    int64 // The number of samples until the end, or a negative number if there is no end.
	pts     int64
}

// newTone makes a source.
//
// Parameters:
//   - c: the filter.
//   - rate: the sample rate.
//   - duration: the duration in microseconds, or a negative number.
func newTone(c *avfilter.Context, rate int, duration int64) tone {
	if duration >= 0 {
		duration = avutil.Rescale(duration, int64(rate), 1e6, avutil.RoundNearest)
	}
	return tone{context: c, rate: rate, left: duration}
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (t *tone) ConfigureOutput(out *avfilter.Link) error {
	out.TimeBase = avutil.Rational{Num: 1, Den: t.rate}
	return nil
}

// next returns the next frame without samples in it. The result is nil at the end.
//
// Parameters:
//   - samples: the number of samples.
func (t *tone) next(samples int) *avutil.Frame {
	out := t.context.Outputs[0]
	if t.left >= 0 {
		samples = int(min(int64(samples), t.left))
		t.left -= int64(samples)
	}
	if samples == 0 {
		out.Finish(io.EOF, t.pts)
		return nil
	}
	frame := out.NewAudioFrame(samples)
	frame.PTS = t.pts
	t.pts += int64(samples)
	return frame
}

// silence is the source anullsrc.
type silence struct {
	tone
	layout  avutil.ChannelLayout
	samples int
}

// newSilence makes the source anullsrc.
func newSilence(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
	return &silence{
		tone:    newTone(c, o.Int("sample_rate", 44100, 1, math.MaxInt32), o.Duration("duration", -1)),
		layout:  avutil.Option(o, "channel_layout", avutil.DefaultLayout(2), avutil.ParseLayout),
		samples: o.Int("nb_samples", 1024, 1, math.MaxUint16),
	}, nil
}

// Negotiate implements [avfilter.Negotiator].
func (s *silence) Negotiate() error {
	s.context.SetCommon(avfilter.Formats{
		SampleFormats: avfilter.AnySampleFormat(), Rates: avfilter.NewList(s.rate), Layouts: avfilter.NewList(s.layout),
	})
	return nil
}

// Activate implements [avfilter.Activator].
func (s *silence) Activate() error {
	out := s.context.Outputs[0]
	if !out.Wanted() {
		return avfilter.ErrNotReady
	}
	frame := s.next(s.samples)
	if frame == nil {
		return nil
	}
	for _, plane := range frame.Data {
		frame.SampleFormat.Silence(plane)
	}
	return out.Push(frame)
}

// These constants describe the table with one period of a sine.
const (
	sineBits      = 15 // The base-2 logarithm of the number of values.
	sineAmplitude = 4095
	sineShift     = 3 // The number of additional bits during the calculation.
)

// newSineTable calculates one period of a sine with integers.
//
// If u = exp(i*a) and v = exp(i*b), then exp(i*(a+b)/2) = (u+v) / length(u+v). Thus each step calculates the values
// between the values of the previous step.
func newSineTable() []int16 {
	const quarter = 1 << (sineBits - 2)
	const amplitude = sineAmplitude << sineShift
	const unit = uint64(amplitude*amplitude) << 32
	table := make([]int16, 1<<sineBits)
	table[quarter] = amplitude
	for step := quarter; step > 1; step /= 2 {
		k := uint32(0x10000) // 65536 * amplitude / length(u+v). In exact values, it is constant in each step.
		for i := 0; i < quarter/2; i += step {
			s := uint32(table[i]) + uint32(table[i+step])
			c := uint32(table[quarter-i]) + uint32(table[quarter-i-step])
			square := s*s + c*c
			// This is the method of Newton for square * k * k = unit.
			for {
				next := uint32((uint64(k) + unit/(uint64(k)*uint64(square)) + 1) >> 1)
				if next == k {
					break
				}
				k = next
			}
			table[i+step/2] = int16((k*s + 0x7FFF) >> 16)
			table[quarter-i-step/2] = int16((k*c + 0x8000) >> 16)
		}
	}
	for i := range table[:quarter+1] {
		table[i] = (table[i] + 1<<(sineShift-1)) >> sineShift
	}
	for i := range quarter {
		table[2*quarter-i] = table[i]
	}
	for i := range 2 * quarter {
		table[2*quarter+i] = -table[i]
	}
	return table
}

// oscillator calculates the phase of a wave. A period has 1<<32 units.
type oscillator struct {
	phase, step                      uint32
	remainder, remainderStep, divide int32 // The part of the phase that is less than one unit.
}

// newOscillator makes an oscillator.
//
// Parameters:
//   - frequency: the frequency.
//   - rate: the sample rate.
func newOscillator(frequency float64, rate int) oscillator {
	limit := math.MaxInt32 / rate
	frequency = math.Mod(frequency, float64(rate))
	den := min(avutil.FromFloat(math.Mod(frequency, 1), limit).Den, limit)
	step := math.Ldexp(frequency, 32) / float64(rate)
	o := oscillator{step: uint32(step), divide: int32(den * rate)}
	o.remainderStep = int32(math.Round((step - float64(o.step)) * float64(o.divide)))
	if o.remainderStep >= o.divide {
		o.step++
		o.remainderStep = 0
	}
	o.remainder = (-o.divide - 1) / 2
	return o
}

// next returns the index in the table of the sine, and moves the phase to the next sample.
func (o *oscillator) next() uint32 {
	index := o.phase >> (32 - sineBits)
	o.phase += o.step
	if o.remainder += o.remainderStep; o.remainder >= 0 {
		o.remainder -= o.divide
		o.phase++
	}
	return index
}

// sine is the source sine. It can also make a beep each second.
type sine struct {
	tone
	samples                 *eval.Expression
	table                   []int16
	signal, beep            oscillator
	beepPosition, beepCount int
}

// newSine makes the source sine.
func newSine(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
	frequency := o.Float("frequency", 440, 0, math.MaxFloat64)
	factor := o.Float("beep_factor", 0, 0, math.MaxFloat64)
	rate := o.Int("sample_rate", 44100, 1, math.MaxInt32)
	duration := o.Duration("duration", 0)
	if duration == 0 {
		duration = -1
	}
	samples, err := eval.Parse(o.String("samples_per_frame", "1024"), strings.Fields("n pts t TB"))
	s := &sine{
		tone: newTone(c, rate, duration), samples: samples, table: newSineTable(), signal: newOscillator(frequency, rate),
	}
	if factor != 0 {
		s.beep, s.beepCount = newOscillator(factor*frequency, rate), rate/25
	}
	return s, err
}

// Negotiate implements [avfilter.Negotiator].
func (s *sine) Negotiate() error {
	s.context.SetCommon(avfilter.Formats{
		SampleFormats: avfilter.NewList(avutil.SampleS16), Rates: avfilter.NewList(s.rate), Layouts: avfilter.NewList(avutil.DefaultLayout(1)),
	})
	return nil
}

// Activate implements [avfilter.Activator].
func (s *sine) Activate() error {
	out := s.context.Outputs[0]
	if !out.Wanted() {
		return avfilter.ErrNotReady
	}
	unit := out.TimeBase.Float()
	samples := int(math.RoundToEven(s.samples.Eval([]float64{float64(out.FramesIn), float64(s.pts), float64(s.pts) * unit, unit})))
	if samples <= 0 {
		samples = 1024
	}
	frame := s.next(samples)
	if frame == nil {
		return nil
	}
	values := avutil.View[int16](frame.Data[0])
	for i := range values {
		values[i] = s.table[s.signal.next()]
		if s.beepPosition < s.beepCount {
			values[i] += s.table[s.beep.next()] * 2
		}
		if s.beepPosition++; s.beepPosition == s.rate {
			s.beepPosition = 0
		}
	}
	return out.Push(frame)
}
