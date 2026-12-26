// The filter asoftclip, which limits the volume without sharp corners.
// Copyright (c) 2019 The FFmpeg Project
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

// Ported to Go from libavfilter/af_asoftclip.c in FFmpeg 9.1.

package sound

import (
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

func init() {
	registerEffects(effectKind{
		name: "asoftclip", description: "Audio Soft Clipper.", options: []string{"type", "threshold", "output", "param", "oversample"},
		commands: avfilter.AllOptions,
		timeline: avfilter.GenericTimeline, formats: realFormats,
		make: func(o *avutil.Options) (processor, error) {
			s := &softClipper{
				shape: o.NamedInt("type", 0, -1, 7, map[string]int{
					"hard": -1, "tanh": 0, "atan": 1, "cubic": 2, "exp": 3, "alg": 4, "quintic": 5, "sin": 6, "erf": 7,
				}),
				threshold: o.Float("threshold", 1, 0.000001, 1), output: o.Float("output", 1, 0.000001, 16),
				param: o.Float("param", 1, 0.01, 3), oversample: o.Int("oversample", 1, 1, 64),
			}
			return &realProcessor{single: runSoftClipper[float32](s), double: runSoftClipper[float64](s)}, nil
		},
	})
}

// softClipper applies a curve to each sample. It can increase the sample rate for this step.
type softClipper struct {
	shape                    int
	threshold, output, param float64
	oversample               int
}

// clipCurve returns the function for the selected shape. Its results are from -1 to 1.
//
// Parameters:
//   - s: the options.
func clipCurve[F real](s *softClipper) func(x F) F {
	m, factor, param := mathOf[F](), 1/F(s.threshold), F(s.param)
	// polynomial makes a curve that is constant above a limit.
	polynomial := func(limit, coefficient, exponent F) func(x F) F {
		return func(x F) F {
			x = F(x * factor)
			if x >= limit || x <= -limit {
				return sign(x)
			}
			return x - F(coefficient*m.pow(x, exponent))
		}
	}
	switch s.shape {
	case -1:
		return func(x F) F { return limited(F(x*factor), -1, 1) }
	case 0:
		return func(x F) F { return m.tanh(F(F(x*factor) * param)) }
	case 1:
		return func(x F) F { return F(2 / math.Pi * float64(m.atan(F(F(x*factor)*param)))) }
	case 2:
		return polynomial(1.5, 0.1481, 3)
	case 3:
		return func(x F) F { return 2/(1+m.exp(F(-2*x*factor))) - 1 }
	case 4:
		return func(x F) F {
			x = F(x * factor)
			return x / m.sqrt(param+F(x*x))
		}
	case 5:
		return polynomial(1.25, 0.08192, 5)
	case 6:
		return func(x F) F {
			x = F(x * factor)
			if math.Abs(float64(x)) >= math.Pi/2 {
				return sign(x)
			}
			return m.sin(x)
		}
	}
	return func(x F) F { return m.erf(F(x * factor)) }
}

// sign returns 1 for a positive number and -1 for all other numbers.
//
// Parameters:
//   - x: the number.
func sign[F real](x F) F {
	if x > 0 {
		return 1
	}
	return -1
}

// runSoftClipper returns the function that prepares the filter for an input.
//
// Parameters:
//   - s: the options.
func runSoftClipper[F real](s *softClipper) func(in *avfilter.Link) change {
	shape, gain := clipCurve[F](s), F(s.output*float64(F(s.threshold)))
	apply := func(samples []F) {
		for i, x := range samples {
			samples[i] = F(shape(x) * gain)
		}
	}
	return func(in *avfilter.Link) change {
		a, b := oversampleFilter[F](in.SampleRate/2, in.SampleRate*s.oversample)
		scale := F(s.oversample) * 0.5
		states := make([][2][4]F, in.Layout.Channels)
		var buffer []F
		return func(frame *avutil.Frame, _ bool) {
			eachChannel(frame, func(c int, samples []F, _ int) {
				if s.oversample == 1 {
					apply(samples)
					return
				}
				buffer = append(buffer[:0], make([]F, len(samples)*s.oversample)...)
				for i, x := range samples {
					buffer[i*s.oversample] = x
				}
				transposedForm2(a, b, &states[c][0], buffer, buffer)
				apply(buffer)
				transposedForm2(a, b, &states[c][1], buffer, buffer)
				for i := range samples {
					samples[i] = F(buffer[i*s.oversample] * scale)
				}
			})
		}
	}
}

// oversampleFilter designs the lowpass filter for a larger sample rate.
//
// Parameters:
//   - frequency: the limit frequency.
//   - rate: the sample rate.
func oversampleFilter[F real](frequency, rate int) (a, b [3]F) {
	w := 2 * math.Pi * float64(frequency) / float64(rate)
	alpha, cosine := libm.Sin(w)/(2*0.8), libm.Cos(w)
	c := crossoverLowPass(alpha, cosine)
	first := c.a[0]
	for i := range 3 {
		c.a[i], c.b[i] = c.a[i]/first, c.b[i]/first
	}
	// The volume of the lowest frequency does not change.
	factor := (c.a[0] + c.a[1] + c.a[2]) / (c.b[0] + c.b[1] + c.b[2])
	for i := range 3 {
		a[i], b[i] = F(c.a[i]), F(c.b[i]*factor)
	}
	return a, b
}
