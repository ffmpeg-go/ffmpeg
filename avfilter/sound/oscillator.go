// filters that use an oscillator
// Copyright (c) 2001-2010 Krzysztof Foltman, Markus Schmidt, Thor Harald Johansen and others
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

// Ported to Go from libavfilter/af_apulsator.c and libavfilter/af_acrusher.c in FFmpeg 9.1.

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
			name: "apulsator", description: "Audio pulsator.",
			options: []string{"level_in", "level_out", "mode", "amount", "offset_l", "offset_r", "width", "timing", "bpm", "ms", "hz"},
			formats: []avutil.SampleFormat{avutil.SampleDouble}, stereo: true,
			make: func(o *avutil.Options) (processor, error) { return stereoEffect[float64]{newPulsator(o)}, nil },
		},
		effectKind{
			name: "acrusher", description: "Reduce audio bit resolution.",
			commands: avfilter.AllOptions,
			options: []string{
				"level_in", "level_out", "bits", "mix", "mode", "dc", "aa", "samples", "lfo", "lforange", "lforate",
			},
			timeline: avfilter.InternalTimeline, formats: []avutil.SampleFormat{avutil.SampleDouble}, make: newCrusher,
		},
	)
}

// oscillator makes a slow wave.
type oscillator struct {
	shape  func(turn float64) float64 // Returns the value at a position. The range of the position is 0 to 1.
	phase  float64
	step   float64 // The change of the phase for each sample.
	offset float64 // The oscillator adds this to the phase.
	width  float64 // The length of a pulse, as a part of the period.
	amount float64 // The factor for the values.
}

// value returns the present value.
func (l *oscillator) value() float64 {
	turn := min(100, l.phase/min(1.99, max(0.01, l.width))+l.offset)
	if turn > 1 {
		turn = math.Mod(turn, 1)
	}
	return l.shape(turn) * l.amount
}

// advance goes to the next sample.
func (l *oscillator) advance() {
	if l.phase = math.Abs(l.phase + l.step); l.phase >= 1 {
		l.phase = math.Mod(l.phase, 1)
	}
}

// oscillatorShapes has the functions for the waves of the filter apulsator.
var oscillatorShapes = []func(turn float64) float64{
	func(turn float64) float64 { return libm.Sin(turn * 2 * math.Pi) },
	func(turn float64) float64 {
		switch {
		case turn > 0.75:
			return float64((turn-0.75)*4) - 1
		case turn > 0.25:
			return float64(-4*turn) + 2
		}
		return turn * 4
	},
	func(turn float64) float64 {
		if turn < 0.5 {
			return -1
		}
		return 1
	},
	func(turn float64) float64 { return float64(turn*2) - 1 },
	func(turn float64) float64 { return 1 - float64(turn*2) },
}

// pulsator moves the sound between the left and the right side.
type pulsator struct {
	levelIn, levelOut, amount float64
	frequency                 float64
	left, right               oscillator
}

// newPulsator makes the filter apulsator.
//
// Parameters:
//   - o: the options.
func newPulsator(o *avutil.Options) *pulsator {
	p := &pulsator{
		levelIn: o.Float("level_in", 1, 0.015625, 64), levelOut: o.Float("level_out", 1, 0.015625, 64), amount: o.Float("amount", 1, 0, 1),
	}
	mode := o.NamedInt("mode", 0, 0, 4, map[string]int{"sine": 0, "triangle": 1, "square": 2, "sawup": 3, "sawdown": 4})
	p.left = oscillator{
		shape: oscillatorShapes[min(max(mode, 0), len(oscillatorShapes)-1)], offset: o.Float("offset_l", 0, 0, 1), amount: p.amount,
		width: o.Float("width", 1, 0, 2),
	}
	p.right = p.left
	p.right.offset = o.Float("offset_r", 0.5, 0, 1)
	beats, milliseconds, hertz := o.Float("bpm", 120, 30, 300), o.Int("ms", 500, 10, 2000), o.Float("hz", 2, 0.01, 100)
	switch o.NamedInt("timing", 2, 0, 2, map[string]int{"bpm": 0, "ms": 1, "hz": 2}) {
	case 0:
		p.frequency = beats / 60
	case 1:
		p.frequency = 1 / (float64(milliseconds) / 1000)
	default:
		p.frequency = hertz
	}
	return p
}

// configure implements [pairProcessor].
func (p *pulsator) configure(in *avfilter.Link) error {
	p.left.step = p.frequency / float64(in.SampleRate)
	p.right.step = p.left.step
	return nil
}

// pair implements [pairProcessor].
func (p *pulsator) pair(left, right float64) (float64, float64) {
	return p.change(&p.left, left), p.change(&p.right, right)
}

// change changes the volume of a sample.
//
// Parameters:
//   - wave: the oscillator of the channel.
//   - sample: the sample.
func (p *pulsator) change(wave *oscillator, sample float64) float64 {
	sample *= p.levelIn
	moving := float64(sample * (float64(wave.value()*0.5) + float64(p.amount/2)))
	wave.advance()
	return (moving + float64(sample*(1-p.amount))) * p.levelOut
}

// crusher decreases the number of bits and the sample rate.
type crusher struct {
	levelIn, levelOut float64
	mix               float64
	logarithmic       bool
	dc, inverseDC     float64 // The factors for the positive and the negative samples.
	smooth            float64 // The part of a step that is not flat.
	flat              float64 // The half of the part that is flat.
	steps, root       float64 // The number of steps, and a value for the logarithmic scale.

	samples       float64 // The mean number of samples with the same value.
	period        int     // The rounded number of samples.
	moving        bool    // An oscillator changes the number of samples.
	depth         float64 // The range for the oscillator.
	least, change float64
	wave          oscillator
	rate          float64 // The frequency of the oscillator.
	holds         []sampleHold
}

// sampleHold decreases the sample rate of a channel.
type sampleHold struct{ target, real, samples, last float64 }

// newCrusher makes the filter acrusher.
//
// Parameters:
//   - o: the options.
func newCrusher(o *avutil.Options) (processor, error) {
	c := &crusher{
		levelIn: o.Float("level_in", 1, 0.015625, 64), levelOut: o.Float("level_out", 1, 0.015625, 64),
		steps: libm.Exp2(o.Float("bits", 8, 1, 64)) - 1, mix: o.Float("mix", 0.5, 0, 1),
		logarithmic: o.NamedInt("mode", 0, 0, 1, map[string]int{"lin": 0, "log": 1}) == 1,
		dc:          o.Float("dc", 1, 0.25, 4), smooth: o.Float("aa", 0.5, 0, 1), samples: o.Float("samples", 1, 1, 250),
		moving: o.Bool("lfo", false), depth: o.Float("lforange", 20, 1, 250), rate: o.Float("lforate", 0.3, 0.01, 200),
	}
	c.inverseDC, c.root, c.flat = 1/c.dc, math.Sqrt(c.steps/2), (1-c.smooth)/2
	c.period = int(math.Round(c.samples))
	c.wave = oscillator{
		shape: func(turn float64) float64 { return libm.Sin(turn * 360 * math.Pi / 180) }, width: 1, amount: 0.5,
	}
	// Move the range of the oscillator into the permitted range.
	radius := float64(c.depth / 2)
	c.least = max(c.samples-radius, 1)
	most := min(c.samples+radius, 250)
	under, over := c.samples-radius-c.least, c.samples+radius-most
	most -= under
	c.least -= over
	c.change = most - c.least
	return c, nil
}

// configure implements [processor].
func (c *crusher) configure(in *avfilter.Link) error {
	c.wave.step = c.rate * (1 / float64(in.SampleRate))
	c.holds = make([]sampleHold, in.Layout.Channels)
	return nil
}

// inherit implements [heir].
func (c *crusher) inherit(previous any) {
	old := previous.(*crusher)
	c.holds, c.wave.phase = old.holds, old.wave.phase
}

// process implements [processor].
func (c *crusher) process(frame *avutil.Frame, disabled bool) {
	samples := avutil.View[float64](frame.Data[0])
	for ; len(samples) >= len(c.holds); samples = samples[len(c.holds):] {
		if c.moving {
			c.samples = c.least + float64(c.change*(c.wave.value()+0.5))
			c.period = int(math.Round(c.samples))
			c.wave.advance()
		}
		for i := range c.holds {
			sample := samples[i]
			held := float64(c.mix*c.hold(&c.holds[i], sample*c.levelIn)) + float64(sample*(1-c.mix)*c.levelIn)
			if !disabled {
				samples[i] = c.reduce(held) * c.levelOut
			}
		}
	}
}

// hold returns the sample for the lower sample rate.
//
// Parameters:
//   - h: the state of the channel.
//   - sample: the input.
func (c *crusher) hold(h *sampleHold, sample float64) float64 {
	h.samples++
	if h.samples >= float64(c.period) {
		h.target += c.samples
		h.real += float64(c.period)
		if h.target+c.samples >= h.real+1 {
			h.last, h.target, h.real = sample, 0, 0
		}
		h.samples = 0
	}
	return h.last
}

// reduce rounds a sample to a smaller number of values.
//
// Parameters:
//   - sample: the sample.
func (c *crusher) reduce(sample float64) float64 {
	if sample > 0 {
		sample *= c.dc
	} else {
		sample *= c.inverseDC
	}
	var result float64
	if !c.logarithmic {
		result = c.round(sample*c.steps, 1, func(step float64) float64 { return step / c.steps })
	} else if sample != 0 {
		square := float64(c.root * c.root)
		result = c.round(float64(c.root*libm.Log(math.Abs(sample)))+square, math.Copysign(1, sample), func(step float64) float64 {
			return libm.Exp(step/c.root - c.root)
		})
	}
	result += float64((sample - result) * c.mix)
	if result > 0 {
		return result * c.inverseDC
	}
	return result * c.dc
}

// round returns the value of the nearest step, or a value between two steps.
//
// Parameters:
//   - position: the position of the sample on the scale of the steps.
//   - sign: the sign of the result.
//   - value: returns the value of a step.
func (c *crusher) round(position, sign float64, value func(step float64) float64) float64 {
	step := math.Round(float64(float32(position)))
	v := value(step)
	between := func() float64 {
		turn := math.Pi * (math.Abs(position-step) - c.flat) / c.smooth
		return 0.5 * (libm.Sin(turn-math.Pi/2) + 1)
	}
	switch {
	case position > step+c.flat:
		v += float64((value(step+1) - v) * between())
	case position < step-c.flat:
		v -= float64((v - value(step-1)) * between())
	}
	return sign * v
}
