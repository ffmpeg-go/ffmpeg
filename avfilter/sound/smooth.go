// The filters adenorm, adecorrelate and adynamicsmooth.
// Copyright (c) 2013-2020 Michael Barbour <barbour.michael.0@gmail.com>
// Copyright (c) 2021 Paul B Mahol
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

// Ported to Go from libavfilter/af_adenorm.c, libavfilter/af_adecorrelate.c and libavfilter/af_adynamicsmooth.c in FFmpeg 9.1.

package sound

import (
	"math"
	"math/rand/v2"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/lfg"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

func init() {
	registerEffects(
		effectKind{
			name: "adenorm", description: "Remedy denormals by adding extremely low-level noise.", options: []string{"level", "type"},
			commands: avfilter.AllOptions,
			timeline: avfilter.GenericTimeline, formats: realFormats,
			make: func(o *avutil.Options) (processor, error) {
				level := libm.Exp(o.Float("level", -351, -451, -90) / 20 * math.Ln10)
				kind := o.NamedInt("type", 0, 0, 3, map[string]int{"dc": 0, "ac": 1, "square": 2, "pulse": 3})
				return &quietNoise{level: level, kind: kind}, nil
			},
		},
		effectKind{
			name: "adecorrelate", description: "Apply decorrelation to input audio.", options: []string{"stages", "seed"},
			timeline: avfilter.GenericTimeline, formats: realFormats[1:],
			make: func(o *avutil.Options) (processor, error) {
				d := &decorrelator{stages: o.Int("stages", 6, 1, 16), seed: rand.Uint32()}
				if seed := o.Int("seed", -1, -1, math.MaxUint32); seed >= 0 {
					d.seed = uint32(seed)
				}
				return d, nil
			},
		},
		effectKind{
			name: "adynamicsmooth", description: "Apply Dynamic Smoothing of input audio.", options: []string{"sensitivity", "basefreq"},
			commands: avfilter.AllOptions,
			timeline: avfilter.InternalTimeline, formats: realFormats[1:],
			make: func(o *avutil.Options) (processor, error) {
				return &smoother{sensitivity: o.Float("sensitivity", 2, 0, 1000000), frequency: o.Float("basefreq", 22050, 2, 1000000)}, nil
			},
		},
	)
}

// quietNoise adds a very quiet sound, because the calculations with extremely small numbers are slow on some processors.
type quietNoise struct {
	level    float64
	kind     int   // The type of the sound: a constant, a change at each sample, a square wave, or pulses.
	position int64 // The number of samples before the present frame.
}

// configure implements [processor].
func (q *quietNoise) configure(*avfilter.Link) error { return nil }

// inherit implements [heir].
func (q *quietNoise) inherit(previous any) { q.position = previous.(*quietNoise).position }

// process implements [processor].
func (q *quietNoise) process(frame *avutil.Frame, _ bool) {
	if frame.SampleFormat.Packed() == avutil.SampleDouble {
		addQuietNoise[float64](q, frame)
	} else {
		addQuietNoise[float32](q, frame)
	}
	q.position += int64(frame.Samples)
}

// addQuietNoise adds the sound to a frame.
//
// Parameters:
//   - q: the filter.
//   - frame: the frame.
func addQuietNoise[F real](q *quietNoise, frame *avutil.Frame) {
	volume := F(q.level)
	sound := []func(n int64) F{
		func(int64) F { return volume },
		func(n int64) F { return volume * F(1-n&1*2) },
		func(n int64) F { return volume * F(1-n>>8&1*2) },
		func(n int64) F {
			if n&255 != 0 {
				return 0
			}
			return volume
		},
	}[q.kind]
	eachChannel(frame, func(_ int, samples []F, _ int) {
		for i := range samples {
			samples[i] += sound(q.position + int64(i))
		}
	})
}

// decorrelator makes the channels less similar. Each channel gets a sequence of allpass filters with random delays.
type decorrelator struct {
	stages  int
	seed    uint32
	filters []shelfDelay // The filters of all channels.
}

// shelfDelay is an allpass filter with a delay. High frequencies become quiet faster than low frequencies.
type shelfDelay struct {
	b0, b1, a1 float64
	in, out    []float64 // The last samples, in rings.
	position   int
}

// configure implements [processor].
func (d *decorrelator) configure(in *avfilter.Link) error {
	const frequency, longLow, longHigh = 1100, 0.1, 0.008 // The two times are for a change of 60 dB.
	generator, rate := lfg.New(d.seed), float64(in.SampleRate)
	tangent := libm.Tan(2 * math.Pi * frequency / rate / 2)
	d.filters = make([]shelfDelay, d.stages*in.Layout.Channels)
	for i := range d.filters {
		delay := float64(float64(generator.Next())/0xffffffff*2.2917e-3) + 0.83333e-3
		samples := math.Round(float64(delay * rate))
		low, high := float64(-60/(longLow*rate)*samples), float64(-60/(longHigh*rate)*samples)
		gainHigh, ratio := libm.Exp10(high/20), libm.Exp10((low-high)/20)
		root := math.Sqrt(ratio)
		a0 := tangent + root
		size := int(samples) + 1
		d.filters[i] = shelfDelay{
			b0: float64((float64(ratio*tangent) - root) / a0 * gainHigh), b1: float64((float64(ratio*tangent) + root) / a0 * gainHigh),
			a1: (tangent - root) / a0, in: make([]float64, size), out: make([]float64, size),
		}
	}
	return nil
}

// process implements [processor].
func (d *decorrelator) process(frame *avutil.Frame, _ bool) {
	eachChannel(frame, func(c int, samples []float64, _ int) {
		for i := range d.filters[c*d.stages:][:d.stages] {
			d.filters[c*d.stages+i].filter(samples)
		}
	})
}

// filter changes samples.
//
// Parameters:
//   - samples: the samples.
func (s *shelfDelay) filter(samples []float64) {
	for i, x := range samples {
		before, after := s.position-1, wrap(s.position+1, len(s.in))
		if before < 0 {
			before = len(s.in) - 1
		}
		y := float64(s.b1*x) + float64(s.b0*s.in[before]) + float64(s.a1*s.in[after]) + s.in[s.position] -
			float64(s.a1*s.out[before]) - float64(s.b0*s.out[after]) - float64(s.b1*s.out[s.position])
		s.in[s.position], s.out[s.position] = x, y
		s.position = after
		samples[i] = y
	}
}

// smoother is a lowpass filter. Its limit frequency increases when the sound changes fast.
type smoother struct {
	sensitivity, frequency float64
	speed                  float64 // The limit frequency divided by the sample rate.
	states                 []struct{ first, second, last float64 }
}

// configure implements [processor].
func (s *smoother) configure(in *avfilter.Link) error {
	s.speed = s.frequency / float64(in.SampleRate)
	s.states = make([]struct{ first, second, last float64 }, in.Layout.Channels)
	return nil
}

// inherit implements [heir].
func (s *smoother) inherit(previous any) {
	s.states = previous.(*smoother).states
}

// process implements [processor].
func (s *smoother) process(frame *avutil.Frame, disabled bool) {
	eachChannel(frame, func(c int, samples []float64, _ int) {
		state := &s.states[c]
		for i, x := range samples {
			before := state.first
			speed := s.speed + float64(s.sensitivity*math.Abs(state.second-before))
			g := min(1, float64(speed*(5.9948827+float64(speed*(-11.969296+float64(speed*15.959062))))))
			state.first += float64(g * (float64(0.5*(x+state.last)) - before))
			state.second += float64(g * (float64(0.5*(state.first+before)) - state.second))
			state.last = x
			if !disabled {
				samples[i] = state.second
			}
		}
	})
}
