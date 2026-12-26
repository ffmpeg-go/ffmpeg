// The filters asubcut, asupercut, asuperpass and asuperstop, which are steep filters, and the filter atilt.
// Copyright (c) 2005 Boðaç Topaktaþ
// Copyright (c) 2020 Paul B Mahol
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

// Ported to Go from libavfilter/af_asupercut.c and libavfilter/af_atilt.c in FFmpeg 9.1.

package sound

import (
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

func init() {
	cut := func(name, description string, high bool, frequency, lowest, highest float64) effectKind {
		return effectKind{
			name: name, description: description, options: []string{"cutoff", "order", "level"},
			timeline: avfilter.GenericTimeline, formats: realFormats,
			make: func(o *avutil.Options) (processor, error) {
				s := &steepFilter{frequency: o.Float("cutoff", frequency, lowest, highest), order: o.Int("order", 10, 3, 20), level: o.Float("level", 1, 0, 1)}
				s.design = func(ratio float64) []biquadCoefficients { return butterworth(s.order, ratio, high) }
				return s.processor(), nil
			},
		}
	}
	band := func(name, description string, stop bool) effectKind {
		return effectKind{
			name: name, description: description, options: []string{"centerf", "order", "qfactor", "level"},
			timeline: avfilter.GenericTimeline, formats: realFormats,
			make: func(o *avutil.Options) (processor, error) {
				s := &steepFilter{frequency: o.Float("centerf", 1000, 2, 999999), order: o.Int("order", 4, 4, 20), level: o.Float("level", 1, 0, 2)}
				quality := o.Float("qfactor", 1, 0.01, 100)
				s.design = func(ratio float64) []biquadCoefficients { return butterworthBand(s.order/2, ratio, quality, stop) }
				return s.processor(), nil
			},
		}
	}
	registerEffects(
		cut("asubcut", "Cut subwoofer frequencies.", true, 20, 2, 200),
		cut("asupercut", "Cut super frequencies.", false, 20000, 20000, 192000),
		band("asuperpass", "Apply high order Butterworth band-pass filter.", false),
		band("asuperstop", "Apply high order Butterworth band-stop filter.", true),
		effectKind{
			name: "atilt", description: "Apply spectral tilt to audio.", options: []string{"freq", "slope", "width", "order", "level"},
			timeline: avfilter.GenericTimeline, formats: realFormats,
			make: func(o *avutil.Options) (processor, error) {
				t := &tilt{
					frequency: o.Float("freq", 10000, 20, 192000), slope: o.Float("slope", 0, -1, 1), width: o.Float("width", 1000, 100, 10000),
					order: o.Int("order", 5, 2, 30), level: o.Float("level", 1, 0, 4),
				}
				return &realProcessor{single: runTilt[float32](t), double: runTilt[float64](t)}, nil
			},
		},
	)
}

// steepFilter is a sequence of filters of the second order.
type steepFilter struct {
	frequency, level float64
	order            int
	design           func(ratio float64) []biquadCoefficients // The parameter is the frequency divided by the sample rate.
}

// processor returns the processor for the filter.
func (s *steepFilter) processor() processor {
	return &realProcessor{single: runSections[float32](s), double: runSections[float64](s)}
}

// runSections returns the function that prepares the filter for an input.
//
// Parameters:
//   - s: the options.
func runSections[F real](s *steepFilter) func(in *avfilter.Link) change {
	return func(in *avfilter.Link) change {
		ratio := s.frequency / float64(in.SampleRate)
		if ratio >= 0.5 {
			return nil
		}
		var filters cascade[F]
		for _, c := range s.design(ratio) {
			filters = append(filters, struct{ a, b [3]F }{
				[3]F{F(c.a[0]), F(c.a[1]), F(c.a[2])}, [3]F{F(c.b[0]), F(c.b[1]), F(c.b[2])},
			})
		}
		states := make([][4]F, in.Layout.Channels*len(filters))
		return func(frame *avutil.Frame, _ bool) {
			eachChannel(frame, func(c int, samples []F, _ int) {
				for i, x := range samples {
					samples[i] = F(float64(x) * s.level)
				}
				filters.process(states[c*len(filters):], samples, samples)
			})
		}
	}
}

// butterworth designs a lowpass or a highpass filter.
//
// Parameters:
//   - order: the order of the filter.
//   - ratio: the limit frequency divided by the sample rate.
//   - high: selects a highpass filter.
func butterworth(order int, ratio float64, high bool) []biquadCoefficients {
	k := libm.Tan(math.Pi * ratio)
	square := float64(k * k)
	var sections []biquadCoefficients
	if order&1 != 0 {
		omega := 2 * k
		s := biquadCoefficients{a: [3]float64{1, (omega - 2) / (2 + omega)}}
		if high {
			s.b[0] = 2 / (2 + omega)
			s.b[1] = -s.b[0]
		} else {
			s.b[0] = omega / (2 + omega)
			s.b[1] = s.b[0]
		}
		sections = append(sections, s)
	}
	for i := range order / 2 {
		q := 1 / (-2 * libm.Cos(math.Pi*(float64(2*(i+1)+order)-1)/float64(2*order)))
		norm := 1 / (1 + k/q + square)
		s := biquadCoefficients{a: [3]float64{1, 2 * (square - 1) * norm, float64((1 - k/q + square) * norm)}}
		if high {
			s.b = [3]float64{norm, -2 * norm, norm}
		} else {
			first := float64(square * norm)
			s.b = [3]float64{first, 2 * first, first}
		}
		sections = append(sections, s)
	}
	return sections
}

// butterworthBand designs a bandpass or a bandstop filter.
//
// Parameters:
//   - count: the number of filters of the second order. If it is odd, the result does not have the second filter of the last pair.
//   - ratio: the frequency of the center divided by the sample rate.
//   - quality: the frequency of the center divided by the width.
//   - stop: selects a bandstop filter.
func butterworthBand(count int, ratio, quality float64, stop bool) []biquadCoefficients {
	center := 2 * math.Pi * ratio
	width := 2 * libm.Tan(center/(2*quality)) / libm.Sin(center)
	half := width / 2
	var sections []biquadCoefficients
	for i := 0; i < count; i += 2 {
		damping := 2 * libm.Sin(float64(float64(i+1)*math.Pi)/float64(2*count))
		a := (1 + float64(half*half)) / (float64(damping*width) / 2)
		d := math.Sqrt(float64(width*damping) / (a + math.Sqrt(float64(a*a)-1)))
		b := float64(damping*half) / d
		w := b + math.Sqrt(float64(b*b)-1)
		for _, tangent := range []float64{float64(w * libm.Tan(center/2)), libm.Tan(center/2) / w} {
			theta := 2 * libm.Atan2(tangent, 1)
			sine, cosine := float64(d/2*libm.Sin(theta)), libm.Cos(theta)
			beta := float64(0.5 * ((1 - sine) / (1 + sine)))
			gamma := float64((0.5 + beta) * cosine)
			s := biquadCoefficients{a: [3]float64{1, -2 * gamma, 2 * beta}}
			if stop {
				alpha := float64(float64(0.5*(0.5+beta)) * ((1 - cosine) / (1 - libm.Cos(center))))
				s.b = [3]float64{2 * alpha, float64(float64(-4*alpha) * libm.Cos(center)), 2 * alpha}
			} else {
				slope := (w - 1/w) / d
				alpha := float64(float64(0.5*(0.5-beta)) * math.Sqrt(1+float64(slope*slope)))
				s.b = [3]float64{2 * alpha, 0, -2 * alpha}
			}
			sections = append(sections, s)
		}
	}
	return sections[:count]
}

// tilt changes the volume of each frequency by a constant number of decibels per octave.
type tilt struct {
	frequency, slope, width, level float64
	order                          int
}

// tiltSection is a filter of the first order.
type tiltSection[F real] struct{ gain, a1, b0, b1 F }

// runTilt returns the function that prepares the filter for an input.
//
// Parameters:
//   - t: the options.
func runTilt[F real](t *tilt) func(in *avfilter.Link) change {
	return func(in *avfilter.Link) change {
		sections, level := tiltSections[F](t, float64(in.SampleRate)), F(t.level)
		states := make([][2]F, t.order*in.Layout.Channels)
		return func(frame *avutil.Frame, _ bool) {
			eachChannel(frame, func(channel int, samples []F, _ int) {
				for i, x := range samples {
					samples[i] = F(x * level)
				}
				for i, s := range sections {
					state := &states[channel*t.order+i]
					last, result := state[0], state[1]
					for n, x := range samples {
						result = F(x*s.b0) + F(last*s.b1) - F(result*s.a1)
						last = x
						samples[n] = F(result * s.gain)
					}
					*state = [2]F{last, result}
				}
			})
		}
	}
}

// tiltSections designs the filters.
//
// Parameters:
//   - t: the options.
//   - rate: the sample rate.
func tiltSections[F real](t *tilt, rate float64) []tiltSection[F] {
	start, period := 2*math.Pi*t.frequency, 1/rate
	step := libm.Pow((t.frequency+t.width)/t.frequency, 1/(float64(t.order)-1))
	// turn corrects a frequency for the bilinear transform.
	turn := func(exponent float64) float64 {
		w := float64(start * libm.Pow(step, exponent))
		return float64(start*libm.Tan(float64(w*period)*0.5)) / libm.Tan(float64(start*period)*0.5)
	}
	c := 1 / libm.Tan(0.5/rate)
	sections := make([]tiltSection[F], t.order)
	for i := range sections {
		zero, pole := turn(-t.slope+float64(i)), turn(float64(i))
		d := pole + c
		sections[i] = tiltSection[F]{gain: F(pole / zero), a1: F((pole - c) / d), b0: F((zero + c) / d), b1: F((zero - c) / d)}
	}
	return sections
}
