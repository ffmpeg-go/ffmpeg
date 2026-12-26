// filters that change high frequencies
// Copyright (c) 2018 Chris Johnson
// Copyright (c) 2001-2010 Krzysztof Foltman, Markus Schmidt, Thor Harald Johansen, Damien Zammit and others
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

// Ported to Go from libavfilter/af_deesser.c and libavfilter/af_aemphasis.c in FFmpeg 9.1.

//
// The filter deesser:
//
// Permission is hereby granted, free of charge, to any person obtaining a copy
// of this software and associated documentation files (the "Software"), to deal
// in the Software without restriction, including without limitation the rights
// to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
// copies of the Software, and to permit persons to whom the Software is
// furnished to do so, subject to the following conditions:
//
// The above copyright notice and this permission notice shall be included in all
// copies or substantial portions of the Software.
//
// THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
// IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
// FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
// AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
// LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
// OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
// SOFTWARE.

package sound

import (
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

func init() {
	registerEffects(
		effectKind{
			name: "deesser", description: "Apply de-essing to the audio.", options: []string{"i", "m", "f", "s"},
			timeline: avfilter.InternalTimeline, formats: []avutil.SampleFormat{avutil.SampleDoublePlanar},
			make: func(o *avutil.Options) (processor, error) {
				return &deesser{
					intensity: o.Float("i", 0, 0, 1), most: o.Float("m", 0.5, 0, 1), frequency: o.Float("f", 0.5, 0, 1),
					mode: o.NamedInt("s", 1, 0, 2, map[string]int{"i": 0, "o": 1, "e": 2}),
				}, nil
			},
		},
		effectKind{
			name: "aemphasis", description: "Audio emphasis.", options: []string{"level_in", "level_out", "mode", "type"},
			commands: avfilter.AllOptions,
			timeline: avfilter.GenericTimeline, formats: []avutil.SampleFormat{avutil.SampleDoublePlanar},
			make: func(o *avutil.Options) (processor, error) {
				return &emphasis{
					levelIn: o.Float("level_in", 1, 0, 64), levelOut: o.Float("level_out", 1, 0, 64),
					production: o.NamedInt("mode", 0, 0, 1, map[string]int{"reproduction": 0, "production": 1}) == 1,
					kind: o.NamedInt("type", 4, 0, 8, map[string]int{
						"col": 0, "emi": 1, "bsi": 2, "riaa": 3, "cd": 4, "50fm": 5, "75fm": 6, "50kf": 7, "75kf": 8,
					}),
				}, nil
			},
		},
	)
}

// deesser makes sharp "s" sounds quieter.
type deesser struct {
	intensity, most, frequency float64
	mode                       int     // The output is the input, the result, or the difference between them.
	limit                      float64 // The largest factor for the volume.
	speed                      float64 // The speed of the lowpass filters.
	channels                   []deesserChannel
}

// deesserChannel is the state of a channel. The filter uses the two branches for alternate samples.
type deesserChannel struct {
	last     [3]float64
	branches [2]struct{ ratio, low float64 }
	branch   int
}

// configure implements [processor].
func (d *deesser) configure(in *avfilter.Link) error {
	scale := float64(in.SampleRate) / 44100
	if in.SampleRate < 44100 {
		scale = 44100 / float64(in.SampleRate)
	}
	d.intensity = libm.Pow(d.intensity, 5) * (8192 / scale)
	d.limit = 1 / libm.Pow(10, (d.most-1)*48/20)
	d.speed = libm.Pow(d.frequency, 2) / scale
	d.channels = make([]deesserChannel, in.Layout.Channels)
	for i := range d.channels {
		for j := range d.channels[i].branches {
			d.channels[i].branches[j].ratio = 1
		}
	}
	return nil
}

// process implements [processor].
func (d *deesser) process(frame *avutil.Frame, disabled bool) {
	eachChannel(frame, func(c int, samples []float64, _ int) {
		for i, sample := range samples {
			result := d.channels[c].filter(d, sample)
			if disabled {
				result = sample
			}
			switch d.mode {
			case 1:
				samples[i] = result
			case 2:
				samples[i] = sample - result
			}
		}
	})
}

// filter returns the result for a sample.
//
// Parameters:
//   - d: the filter.
//   - sample: the sample.
func (c *deesserChannel) filter(d *deesser, sample float64) float64 {
	c.last = [3]float64{sample, c.last[0], c.last[1]}
	change, before := c.last[0]-c.last[1], c.last[1]-c.last[2]
	second := float64(change*(change/1.3)) - float64(before*(change/1.3))
	sense := second * (second / 1.3)
	attack := 7 + float64(sense*1024)
	sense = min(1+float64(d.intensity*d.intensity*sense), d.intensity)
	recovery := 1 + 0.01/sense

	b := &c.branches[c.branch]
	c.branch ^= 1
	part := float64((1 - math.Abs(sample)) * d.speed)
	b.low = float64(b.low*(1-part)) + float64(sample*part)
	if b.ratio < sense {
		b.ratio = (float64(b.ratio*attack) + sense) / (attack + 1)
	} else {
		b.ratio = 1 + (b.ratio-1)/recovery
	}
	b.ratio = min(b.ratio, d.limit)
	return b.low + (sample-b.low)/b.ratio
}

// emphasis applies or removes the frequency response of records, compact discs and FM radio.
type emphasis struct {
	levelIn, levelOut float64
	production        bool // Apply the response. The alternative is to remove it.
	kind              int
	sections          []biquadCoefficients // The filters. The first one is a lowpass filter if there are two.
	states            [][2]biquadState     // The states of the filters for each channel.
}

// emphasisTimes has the time constants of the kinds of emphasis in seconds. The first three kinds have frequencies in Hz.
// The other times of the last two kinds are parts of the first time.
var emphasisTimes = [7][3]float64{
	{100, 500, 1590}, {70, 500, 2500}, {50, 353, 3180},
	{0.003180, 0.000318, 0.000075}, {0.000050, 0.000015, 0.0000001},
	{0.000050}, {0.000075},
}

// configure implements [processor].
func (e *emphasis) configure(in *avfilter.Link) error {
	e.states = make([][2]biquadState, in.Layout.Channels)
	rate := float64(in.SampleRate)
	if e.kind >= len(emphasisTimes) {
		e.sections = []biquadCoefficients{e.shelf(rate)}
		return nil
	}
	// These are the angular frequencies at which the response changes.
	var w [3]float64
	times := emphasisTimes[e.kind]
	if times[1] == 0 {
		times[1], times[2] = times[0]/20, times[0]/50
	}
	for i, v := range times {
		if e.kind >= 3 {
			v = 1 / (2 * math.Pi * v)
		}
		w[i] = v * (2 * math.Pi)
	}
	t := 1 / rate
	pole := [3]float64{
		4 + float64(2*w[0]*t) + float64(2*w[2]*t) + float64(w[0]*w[2]*t*t), -8 + float64(2*w[0]*w[2]*t*t),
		4 - float64(2*w[0]*t) - float64(2*w[2]*t) + float64(w[0]*w[2]*t*t),
	}
	zero := [3]float64{float64(2*t) + float64(w[1]*t*t), 2 * w[1] * t * t, float64(-2*t) + float64(w[1]*t*t)}
	if e.production {
		pole, zero = zero, pole
	}
	c, scale := biquadCoefficients{a: [3]float64{1}}, 1/pole[0]
	for i := range 3 {
		c.b[i] = zero[i] * scale
		if i > 0 {
			c.a[i] = pole[i] * scale
		}
	}
	// The gain must be 1 at 1 kHz.
	inverse := 1 / responseAt(&c, 1000, rate)
	for i := range c.b {
		c.b[i] *= inverse
	}
	e.sections = []biquadCoefficients{lowpassAt(min(0.45*rate, 21000), rate), c}
	return nil
}

// shelf returns the filter for the last two kinds of emphasis.
//
// Parameters:
//   - rate: the sample rate.
func (e *emphasis) shelf(rate float64) biquadCoefficients {
	time, divisor := 0.000050, 4750.0
	if e.kind == 8 {
		time, divisor = 0.000075, 3269
	}
	corner, half := 1/(2*math.Pi*time), rate*0.5
	peak := math.Sqrt(1 + half*half/(corner*corner))
	frequency := math.Sqrt((peak - 1) * corner * corner)
	quality := libm.Pow(rate/divisor+19.5, -0.25)
	if !e.production {
		peak = 1 / peak
	}
	gain, angle := math.Sqrt(peak), frequency*2*math.Pi/rate
	alpha, cosine := libm.Sin(angle)/(2*quality), libm.Cos(angle)
	side, scaled := float64(2*math.Sqrt(gain)*alpha), float64((gain-1)*cosine)
	inverse := 1 / ((gain + 1) - scaled + side)
	return biquadCoefficients{
		a: [3]float64{1, 2 * ((gain - 1) - float64((gain+1)*cosine)) * inverse, ((gain + 1) - scaled - side) * inverse},
		b: [3]float64{
			gain * ((gain + 1) + scaled + side) * inverse, -2 * gain * ((gain - 1) + float64((gain+1)*cosine)) * inverse,
			gain * ((gain + 1) + scaled - side) * inverse,
		},
	}
}

// lowpassAt returns a lowpass filter.
//
// Parameters:
//   - frequency: the limit of the frequencies.
//   - rate: the sample rate.
func lowpassAt(frequency, rate float64) biquadCoefficients {
	angle := 2 * math.Pi * frequency / rate
	cosine, alpha := libm.Cos(angle), libm.Sin(angle)/(2*0.707)
	inverse := 1 / (1 + alpha)
	outer := float64(inverse * (1 - cosine) * 0.5)
	return biquadCoefficients{
		a: [3]float64{1, -2 * cosine * inverse, (1 - alpha) * inverse}, b: [3]float64{outer, outer + outer, outer},
	}
}

// responseAt returns the gain of a filter at a frequency.
//
// Parameters:
//   - c: the filter.
//   - frequency: the frequency.
//   - rate: the sample rate.
func responseAt(c *biquadCoefficients, frequency, rate float64) float64 {
	angle := frequency * (2 * math.Pi / rate)
	re, im := libm.Cos(angle), -libm.Sin(angle)
	square := float64(re*re) - float64(im*im)
	size := func(c [3]float64) float64 {
		return libm.Hypot(c[0]+float64(c[1]*re)+float64(c[2]*square), float64(c[1]*im)+float64(2*c[2]*re*im))
	}
	return size(c.b) / size(c.a)
}

// inherit implements [heir].
func (e *emphasis) inherit(previous any) {
	e.states = previous.(*emphasis).states
}

// process implements [processor].
func (e *emphasis) process(frame *avutil.Frame, _ bool) {
	eachChannel(frame, func(c int, samples []float64, _ int) {
		gain(samples, e.levelIn)
		for i := range e.sections {
			directForm2(e.sections[i].a, e.sections[i].b, (*[4]float64)(&e.states[c][i]), samples, samples)
		}
		gain(samples, e.levelOut)
	})
}
