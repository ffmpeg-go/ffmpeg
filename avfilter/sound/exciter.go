// The filter aexciter, which adds harmonics to the high frequencies.
// Copyright (c) Markus Schmidt and Christian Holschuh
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

// Ported to Go from libavfilter/af_aexciter.c in FFmpeg 9.1.

package sound

import (
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

func init() {
	registerEffects(effectKind{
		name: "aexciter", description: "Enhance high frequency part of audio.",
		commands: avfilter.AllOptions,
		options:  []string{"level_in", "level_out", "amount", "drive", "blend", "freq", "ceil", "listen"},
		timeline: avfilter.InternalTimeline, formats: []avutil.SampleFormat{avutil.SampleDouble},
		make: func(o *avutil.Options) (processor, error) {
			return &exciter{
				levelIn: o.Float("level_in", 1, 0, 64), levelOut: o.Float("level_out", 1, 0, 64), amount: o.Float("amount", 1, 0, 64),
				drive: o.Float("drive", 8.5, 0.1, 10), blend: o.Float("blend", 0, -10, 10), frequency: o.Float("freq", 7500, 2000, 12000),
				ceiling: o.Float("ceil", 9999, 9999, 20000), listen: o.Bool("listen", false),
			}, nil
		},
	})
}

// exciter distorts the high frequencies and adds the result to the sound.
type exciter struct {
	levelIn, levelOut, amount, drive, blend, frequency, ceiling float64
	listen                                                      bool // The output contains only the new harmonics.

	// These are the parameters of the distortion. The curve has a different shape for positive and for negative samples.
	positive, negative struct{ constant, linear, offset float64 }
	scale, decay       float64
	high, low          struct{ a, b [3]float64 } // The filters for the frequency and for the ceiling.
	channels           []exciterChannel
}

// exciterChannel is the state of a channel.
type exciterChannel struct {
	high          [4][4]float64
	low           [2][4]float64
	medium, value float64
}

// rootOf returns the square root of the absolute value of x. The result for a very small number is zero.
//
// Parameters:
//   - x: the number.
func rootOf(x float64) float64 { return math.Sqrt(notTiny(math.Abs(x))) }

// notTiny returns x, or zero if x is very small.
//
// Parameters:
//   - x: the number.
func notTiny(x float64) float64 {
	if math.Abs(x) > 0.00000001 {
		return x
	}
	return 0
}

// configure implements [processor].
func (e *exciter) configure(in *avfilter.Link) error {
	drive := 12 / e.drive
	balance := drive / (10.5 - e.blend) * 780 / 33
	square := float64(drive * drive)
	p, n := &e.positive, &e.negative
	p.linear = rootOf(2*square-1) + 1
	p.offset = (2 - p.linear) / 2
	p.constant = (square - p.linear + 1) / 2
	k := p.linear / rootOf(2*rootOf(2*square-1)-float64(2*drive*drive))
	sum := float64(k*k) + 1
	n.offset = -balance / rootOf(sum)
	n.linear = float64(2*k*balance) / rootOf(sum)
	n.constant = float64(balance*balance) / sum
	e.scale = 2 / (float64(2*n.offset) + rootOf(float64(2*n.linear)+float64(4*n.constant)-1) + 1)
	rate := float64(in.SampleRate)
	e.decay = float64(0.1*rate) / (float64(0.1*rate) + 1)

	for _, f := range []struct {
		filter    *struct{ a, b [3]float64 }
		design    func(alpha, cosine float64) biquadCoefficients
		frequency float64
	}{{&e.high, crossoverHighPass, e.frequency}, {&e.low, crossoverLowPass, e.ceiling}} {
		w := 2 * math.Pi * f.frequency / rate
		c := f.design(libm.Sin(w)/(2*0.707), libm.Cos(w))
		for i := range 3 {
			f.filter.a[i], f.filter.b[i] = c.a[i]/c.a[0], c.b[i]/c.a[0]
		}
	}
	e.channels = make([]exciterChannel, in.Layout.Channels)
	return nil
}

// inherit implements [heir].
func (e *exciter) inherit(previous any) {
	e.channels = previous.(*exciter).channels
}

// process implements [processor].
func (e *exciter) process(frame *avutil.Frame, disabled bool) {
	original := 1.
	if e.listen {
		original = 0
	}
	var buffer []float64
	eachChannel(frame, func(channel int, samples []float64, step int) {
		c := &e.channels[channel]
		buffer = buffer[:0]
		for i := 0; i < len(samples); i += step {
			buffer = append(buffer, float64(samples[i]*e.levelIn))
		}
		c.distort(e, buffer)
		if disabled {
			return
		}
		for i, x := range buffer {
			x = float64(x*e.amount) + float64(original*samples[i*step])
			samples[i*step] = float64(x * e.levelOut)
		}
	})
}

// distort replaces samples with the harmonics of their high frequencies.
//
// Parameters:
//   - e: the filter.
//   - samples: the samples.
func (c *exciterChannel) distort(e *exciter, samples []float64) {
	transposedForm2(e.high.a, e.high.b, &c.high[0], samples, samples)
	transposedForm2(e.high.a, e.high.b, &c.high[1], samples, samples)
	p, n := &e.positive, &e.negative
	for i, x := range samples {
		var medium float64
		if x >= 0 {
			medium = float64((rootOf(p.constant+float64(x*(p.linear-x))) + p.offset) * e.scale)
		} else {
			medium = -float64((rootOf(n.constant-float64(x*(n.linear+x))) + n.offset) * e.scale)
		}
		x = float64(e.decay * (medium - c.medium + c.value))
		c.medium, c.value = notTiny(medium), notTiny(x)
		samples[i] = x
	}
	transposedForm2(e.high.a, e.high.b, &c.high[2], samples, samples)
	transposedForm2(e.high.a, e.high.b, &c.high[3], samples, samples)
	if e.ceiling >= 10000 {
		transposedForm2(e.low.a, e.low.b, &c.low[0], samples, samples)
		transposedForm2(e.low.a, e.low.b, &c.low[1], samples, samples)
	}
}
