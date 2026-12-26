// libSoX synth - Synthesizer Effect.
// Copyright (c) 2001-2009 SoX contributors
// Copyright (c) Jan 2001  Carsten Borchardt
// Copyright (c) 2006-2013 robs@users.sourceforge.net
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

// Ported to Go from src/synth.c and src/effects_i.c in sox_ng 14.9.0.1. Refer to synth.go for the notice of synth.c.

package modulation

import (
	"errors"
	"math"

	"github.com/avsuite-go/ffmpeg/internal/libm"
	"github.com/avsuite-go/ffmpeg/sox/effect"
)

// These are the numbers of the characters in the text sweeps.
const (
	sweepLinear = iota
	sweepSquare
	sweepExponential
	sweepCycles // The same, but the frequency changes only at the start of a cycle.
)

// source makes the synthetic sound of a channel.
type source interface {
	// next returns the subsequent sample, from -1 to 1. The parameter is the number of samples before it.
	next(done int64) float64
}

// noise is a source that uses only random numbers.
type noise func() float64

// next implements source.
func (n noise) next(int64) float64 { return n() }

// newSource makes the source for the arguments.
//
// Parameters:
//   - c: the context.
//   - total: the number of samples, or 0 if it is not known.
func (v *voiceOptions) newSource(c *effect.Context, total int64) (source, error) {
	switch random := c.Random; v.form {
	case formWhite:
		return noise(random.Float), nil
	case formTPDF:
		return noise(func() float64 {
			first := random.Float()
			return float64(.5*first) + float64(.5*random.Float())
		}), nil
	case formPink:
		return noise(newPinkNoise(random)), nil
	case formBrown:
		last := 0.
		return noise(func() float64 {
			for {
				if d := last + float64(random.Float()*(1./16)); math.Abs(d) <= 1 {
					last = d
					return d
				}
			}
		}), nil
	case formPluck:
		return newString(v, c)
	}
	return newTone(v, c.In.Rate, total), nil
}

// newPinkNoise makes a noise that has the same power in each octave. This is the refined method of Paul Kellet.
//
// Parameters:
//   - random: the generator.
func newPinkNoise(random *effect.Random) func() float64 {
	const unit = .125 / effect.Scale
	var c [7]float64
	return func() float64 {
		d := float64(random.Next())
		c[0] = float64(.99886*c[0]) + float64(d*(.0555179*unit))
		c[1] = float64(.99332*c[1]) + float64(d*(.0750759*unit))
		c[2] = float64(.96900*c[2]) + float64(d*(.1538520*unit))
		c[3] = float64(.86650*c[3]) + float64(d*(.3104856*unit))
		c[4] = float64(.55000*c[4]) + float64(d*(.5329522*unit))
		c[5] = float64(-.7616*c[5]) - float64(d*(.0168980*unit))
		sum := c[0] + c[1] + c[2] + c[3] + c[4] + c[5] + c[6] + float64(d*(.5362*unit))
		c[6] = d * (.115926 * unit)
		return sum
	}
}

// tone is a source that repeats a form.
type tone struct {
	*voiceOptions
	rate       float64
	wave       func(phase float64) float64 // The form for a phase from 0 to 1.
	frequency  float64
	change     float64 // The meaning depends on the type of the sweep.
	cycleStart float64 // For sweepCycles: the time of the last change in seconds.
}

// newTone makes a tone.
//
// Parameters:
//   - v: the arguments.
//   - rate: the sample rate.
//   - total: the number of samples, or 0 if it is not known.
func newTone(v *voiceOptions, rate float64, total int64) *tone {
	t := &tone{voiceOptions: v, rate: rate, frequency: v.first, wave: v.waveform()}
	n := float64(total)
	switch v.sweep {
	case sweepLinear:
		if total > 0 {
			t.change = (v.last - v.first) / n / 2
		}
	case sweepSquare:
		if total > 0 {
			t.change = math.Sqrt(math.Abs(v.last-v.first)) / n / math.Sqrt(3)
		}
		if v.first > v.last {
			t.change = -t.change
		}
	case sweepExponential:
		t.change = 1
		if total > 0 {
			t.change = math.Log(v.last/v.first) / n * rate
		}
		t.frequency /= t.change
	case sweepCycles:
		t.change = 1
		if total > 0 {
			t.change = (math.Log(v.last) - math.Log(v.first)) / n
		}
	}
	return t
}

// next implements source.
func (t *tone) next(samples int64) float64 {
	done := float64(samples)
	var phase float64
	switch t.sweep {
	case sweepLinear:
		phase = (t.frequency + float64(done*t.change)) * done / t.rate
	case sweepSquare:
		d := done * t.change
		phase = (t.frequency + math.Copysign(d*d, t.change)) * done / t.rate
	case sweepExponential:
		phase = t.frequency * libm.FastExp(t.change*done/t.rate)
	case sweepCycles:
		f := t.frequency * libm.FastExp(done*t.change)
		time := done / t.rate
		elapsed := time - t.cycleStart
		if f*elapsed >= 1 {
			t.cycleStart += 1 / f
			elapsed = time - t.cycleStart
		}
		phase = f * elapsed
	}
	phase = float64(phase) + t.phase
	return t.wave(phase - math.Trunc(phase))
}

// waveform returns the function for the form.
func (v *voiceOptions) waveform() func(phase float64) float64 {
	usual := func(value, usual float64) float64 {
		if value < 0 {
			return usual
		}
		return value
	}
	switch v.form {
	case formSquare:
		high := usual(v.shape[0], .5) // The part of the cycle at the high level.
		return func(x float64) float64 {
			if x < high {
				return 1
			}
			return -1
		}
	case formSawtooth:
		return func(x float64) float64 { return -1 + float64(2*x) }
	case formTriangle:
		top := usual(v.shape[0], .5) // The position of the maximum.
		return func(x float64) float64 {
			if x < top {
				return -1 + float64(2*x/top)
			}
			return 1 - float64(2*(x-top)/(1-top))
		}
	case formTrapezium:
		return trapezium(v.shape)
	case formExponential:
		top := usual(v.shape[0], .5)
		low := effect.FromDecibels(usual(v.shape[1], .5) * -200)
		scale := math.Log(1 / low)
		return func(x float64) float64 {
			if x < top {
				x = low * libm.FastExp(x*scale/top)
			} else {
				x = low * libm.FastExp((1-x)*scale/(1-top))
			}
			return float64(x*2) - 1
		}
	}
	return func(x float64) float64 { return math.Sin(2 * math.Pi * x) }
}

// trapezium returns the function for the form "trapezium".
//
// Parameters:
//   - shape: the ends of the rising part, of the high part and of the falling part. A negative value is not set.
func trapezium(shape [3]float64) func(x float64) float64 {
	up, high, down := shape[0], shape[1], shape[2]
	switch {
	case up < 0:
		up, high, down = .1, .5, .6
	case high < 0 && up <= .5: // Make a symmetrical form.
		high = (1 - float64(2*up)) / 2
		down = float64(high) + up
	case high < 0:
		high, down = up, 1
	case down < 0:
		down = 1
	}
	return func(x float64) float64 {
		switch {
		case x < up:
			return -1 + float64(2*x/up)
		case x < high:
			return 1
		case x < down:
			return 1 - float64(2*(x-high)/(down-high))
		}
		return -1
	}
}

// pluckedString is a source that has the sound of a string. It is a delay line with noise at the start and with filters
// in the feedback.
type pluckedString struct {
	samples                 []float64
	position                int
	low0, low1              float64 // The coefficients of the low-pass filter.
	high0, high1            float64 // The coefficients of the high-pass filter.
	fraction                float64 // The coefficient of the all-pass filter, for the fraction of the delay.
	lowOut, highOut, allOut float64
	highIn, allIn           float64
}

// newString makes a string and excites it.
//
// Parameters:
//   - v: the arguments.
//   - c: the context.
func newString(v *voiceOptions, c *effect.Context) (source, error) {
	rate, frequency := c.In.Rate, v.first
	if rate < 44100 || rate > 48000 {
		return nil, errors.New("the sample rate for the type pluck must be from 44100 to 48000. Use the effect \"rate\" before")
	}
	sustain, colors := v.shape[0], [2]float64{v.shape[1], v.shape[2]}
	if sustain < 0 {
		sustain = .4
	}
	if colors[0] < 0 {
		colors = [2]float64{.2, .9}
	}

	const decay = -2 // In dB for each second.
	limit := min(912, 266+float64(106*math.Log(frequency)))
	d := effect.FromDecibels(decay / frequency)
	d *= d
	d = (float64(d*libm.Cos(2*math.Pi*limit/rate)) - 1) / (float64(d) - 1)
	s := &pluckedString{low0: d - math.Sqrt(float64(d*d)-1)}
	s.low1 = (1 - s.low0) * libm.Exp(-2e4/(.05+sustain)/frequency/rate)
	s.high0 = libm.Exp(-2 * math.Pi * 10 / rate)
	s.high1 = (1 + s.high0) * .5
	d = s.low0 / (s.low0 + s.low1)
	length := rate/frequency - d
	s.samples = make([]float64, int(length))
	fraction := length - float64(len(s.samples))
	s.fraction = (1 - fraction) / (1 + fraction)

	for i, color := range colors {
		if color < 0 {
			break
		}
		random := c.Random
		if v.phase == 0 {
			own := effect.Random(float64(color*100) + .5) // Each string then has the same sound.
			random = &own
		}
		s.excite(random, math.Pow(2, 4*(color-1)), 1-float64(.3*float64(i)))
	}
	s.prepare()
	return s, nil
}

// excite adds noise to the string.
//
// Parameters:
//   - random: the generator.
//   - color: the difference between two samples. If it is 1, the noise is white.
//   - level: the level.
func (s *pluckedString) excite(random *effect.Random, color, level float64) {
	last := 0.
	for i := range s.samples {
		d := 2.
		for math.Abs(d) > 1 {
			d = last + float64(random.Float()*color)
		}
		s.samples[i] += float64(d * level)
		if color != 1 {
			last = d
		}
	}
}

// prepare sends the noise through the filters, and changes its level to the maximum.
func (s *pluckedString) prepare() {
	var low, high float64
	for i, v := range s.samples {
		x := float64(i) / float64(len(s.samples))
		s.lowOut = float64(v*s.low1) + float64(s.lowOut*s.low0)
		s.allOut = float64(s.lowOut*s.fraction) + s.allIn - float64(s.allOut*s.fraction)
		s.allIn = s.lowOut
		v = float64(v*(1-x)) + float64(s.allOut*x)
		s.samples[i] = v
		low, high = min(low, v), max(high, v)
	}
	for i, v := range s.samples {
		s.samples[i] = (float64(2*v) - high - low) / (high - low)
	}
}

// next implements source.
func (s *pluckedString) next(int64) float64 {
	d := s.samples[s.position]
	s.highOut = float64((d-s.highIn)*s.high1) + float64(s.highOut*s.high0)
	s.highIn = d
	s.lowOut = float64(d*s.low1) + float64(s.lowOut*s.low0)
	s.allOut = float64((s.lowOut-s.allOut)*s.fraction) + s.allIn
	s.allIn = s.lowOut
	s.samples[s.position] = s.allOut
	if s.position++; s.position == len(s.samples) {
		s.position = 0
	}
	return max(-1, min(1, s.highOut))
}

// tuningWithKey returns the frequencies of notes for a tuning that depends on the key.
//
// Parameters:
//   - key: the first note of the scale, in semitones above A.
//   - octaves: the distance of a note from the key in octaves, for a number of semitones from 0 to 12.
func tuningWithKey(key int, octaves func(semitones int) float64) func(float64) float64 {
	return func(note float64) float64 {
		whole := int(math.Floor(note))
		step := ((whole-key)%12 + 12) % 12
		first, second := octaves(step), octaves(step+1)
		return 440 * math.Pow(2, float64(whole-step)/12+first+float64((second-first)*(note-float64(whole))))
	}
}

// justTuning uses the ratios of small integers.
//
// Parameters:
//   - key: refer to tuningWithKey.
func justTuning(key int) func(float64) float64 {
	ratios := [...]float64{1, 16. / 15, 9. / 8, 6. / 5, 5. / 4, 4. / 3, 7. / 5}
	return tuningWithKey(key, func(semitones int) float64 {
		if semitones > 6 {
			return 1 - math.Log(ratios[12-semitones])/math.Log(2)
		}
		return math.Log(ratios[semitones]) / math.Log(2)
	})
}

// pythagoreanTuning uses only the ratios 2 and 3/2. As in SoX, it uses a ratio as a number of octaves, which is not the
// correct formula.
//
// Parameters:
//   - key: refer to tuningWithKey.
func pythagoreanTuning(key int) func(float64) float64 {
	ratios := [...]float64{1, 256. / 243, 9. / 8, 32. / 27, 81. / 64, 4. / 3, 729. / 512, 3. / 2, 128. / 81, 27. / 16, 16. / 9,
		243. / 128, 2}
	return tuningWithKey(key, func(semitones int) float64 { return ratios[semitones] - 1 })
}
