// Effect: dither/noise-shape   Copyright (c) 2008-9 robs@users.sourceforge.net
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

// Ported to Go from src/dither.c and src/dither.h in sox_ng 14.9.0.1.

// Package dither has the effects that decrease the number of bits of the samples.
package dither

import (
	"errors"
	"math"

	"github.com/avsuite-go/ffmpeg/sox/effect"
)

func init() {
	effect.Register(&effect.Descriptor{Name: "dither", Usage: "[-S|-s|-f filter] [-a] [-p precision]", New: newDither})
}

// dither is the effect "dither". It adds noise before it removes bits, so that the error is not related to the sound.
type dither struct {
	shape     int // The number of the name of the filter for the noise. Zero is no filter.
	sloped    bool
	automatic bool
	precision int // Zero for the precision that the user of the chain wants.
}

// newDither makes the effect "dither".
func newDither(args []string) (effect.Effect, error) {
	a := effect.Arguments{List: args}
	d := &dither{}
	for {
		option, value := a.Option("aSsf:p:")
		if option == 0 {
			break
		}
		switch option {
		case 'a':
			d.automatic = true
		case 'S':
			d.sloped = true
		case 's':
			d.shape = effect.FindName("shibata", shapeNames...)
		case 'f':
			if d.shape = effect.FindName(value, shapeNames...); d.shape < 0 {
				return nil, errors.New("the filter " + value + " does not exist")
			}
		case 'p':
			d.precision = int(a.Limited("precision", value, 1, 24))
		}
	}
	return d, a.Finish()
}

// Start implements [effect.Effect].
func (d *dither) Start(c *effect.Context) ([]effect.Processor, error) {
	precision := d.precision
	if precision == 0 {
		precision = c.Wanted.Precision
	}
	if precision == 0 {
		return nil, errors.New("give the precision")
	}
	if c.In.Precision <= precision || precision > 24 {
		return nil, nil
	}
	c.Out.Precision = c.In.Precision
	if precision == 1 {
		return (&sdm{}).start(c)
	}

	filter := findShape(d.shape, c.In.Rate)
	gain := 1.
	if filter != nil {
		gain = effect.FromDecibels(float64(filter.gain) * .1)
	} else if d.shape > 0 {
		d.sloped = d.sloped || c.In.Rate >= 22050
		c.Warn("there is no filter %q for a rate of %g Hz. The noise has no filter", shapeNames[d.shape], c.In.Rate)
	}
	if c.In.Headroom != nil {
		step := float64(int(1) << (31 - precision))
		*c.In.Headroom *= (effect.MaxSample - float64(step*(float64(2*gain)+1))) / (effect.MaxSample - step)
	}
	return effect.PerChannel(c, func(channel int) effect.Processor {
		q := quantizer{
			context: c, precision: precision, automatic: d.automatic, highest: 1<<(precision-1) - 1,
			random: effect.Random(c.Random.Next() + int32(channel)),
		}
		if filter == nil {
			return &plain{quantizer: q, sloped: d.sloped}
		}
		s := &shaped{quantizer: q, forward: filter.coefficients}
		if filter.feedback {
			n := len(s.forward) / 2
			s.forward, s.feedback = s.forward[:n], s.forward[n:]
			s.outputs = make([]float64, 2*n)
		}
		s.errors = make([]float64, 2*len(s.forward))
		return s
	}), nil
}

// quantizer has the functions that all types of dither use.
type quantizer struct {
	context   *effect.Context
	random    effect.Random
	precision int
	highest   int // The largest value at the output precision.

	automatic bool   // Stop if the input does not need more bits.
	history   uint32 // The last bits show which samples needed more bits.
	off       bool
}

// examine finds if the dither must start or stop. It returns true if it stops now.
//
// Parameters:
//   - sample: the subsequent sample.
func (q *quantizer) examine(sample int32) (stopped bool) {
	if !q.automatic {
		return false
	}
	q.history <<= 1
	if uint32(sample)&(math.MaxUint32>>q.precision) != 0 {
		q.history |= 1
	}
	stopped = q.history == 0 && !q.off
	q.off = q.history == 0
	return stopped
}

// noise returns a random number that is not larger than one half of a step.
func (q *quantizer) noise() float64 { return float64(q.random.Next() >> q.precision) }

// step returns the distance between two output samples.
func (q *quantizer) step() float64 { return float64(int(1) << (32 - q.precision)) }

// round returns the nearest number of steps.
//
// Parameters:
//   - value: the value.
func (q *quantizer) round(value float64) int {
	value /= q.step()
	if value < 0 {
		return int(value - .5)
	}
	return int(value + .5)
}

// sample changes a number of steps to a sample.
//
// Parameters:
//   - steps: the number of steps.
//   - lowest: the minimum that is not too low.
func (q *quantizer) sample(steps, lowest int) int32 {
	switch {
	case steps < lowest:
		q.context.Clips++
		return effect.MinSample
	case steps > q.highest:
		q.context.Clips++
		steps = q.highest
	}
	return int32(steps << (32 - q.precision))
}

// plain adds noise that has no filter.
type plain struct {
	quantizer
	sloped bool // Use each random number two times, so that the noise has more high frequencies.
	last   float64
}

// Flow implements [effect.Processor].
func (p *plain) Flow(in, out []int32) (int, int, error) {
	n := min(len(in), len(out))
	for i, v := range in[:n] {
		p.examine(v)
		if p.off {
			out[i] = v
			continue
		}
		first := p.noise()
		second := -p.last
		if !p.sloped {
			second = p.noise()
		}
		p.last = first
		// SoX also counts the lowest value as too low.
		out[i] = p.sample(p.round(float64(v)+first+second), -p.highest)
	}
	return n, n, nil
}

// shaped adds noise and moves its power to frequencies where the ear is less sensitive.
type shaped struct {
	quantizer
	forward, feedback []float64 // The coefficients for the errors and for the output of the filter.
	errors, outputs   []float64 // The last values, two times, so that they always follow each other.
	place             int
}

// Flow implements [effect.Processor].
func (s *shaped) Flow(in, out []int32) (int, int, error) {
	n := min(len(in), len(out))
	for i, v := range in[:n] {
		if s.examine(v) {
			clear(s.errors)
			clear(s.outputs)
		}
		if s.off {
			out[i] = v
			continue
		}
		first, second := s.noise(), s.noise()
		wanted := s.filter(float64(v))
		steps := s.round(wanted + first + second)
		s.remember(s.errors, float64(float64(steps)*s.step())-wanted)
		out[i] = s.sample(steps, -s.highest-1)
	}
	return n, n, nil
}

// filter subtracts the last errors from a sample, and moves the place for the subsequent error.
//
// Parameters:
//   - sample: the sample.
func (s *shaped) filter(sample float64) float64 {
	size := len(s.forward)
	errors := s.errors[s.place:][:size]
	if s.place--; s.place < 0 {
		s.place = size - 1
	}
	if s.feedback == nil {
		for i, c := range s.forward {
			sample -= float64(c * errors[i])
		}
		return sample
	}
	sum := 0.
	outputs := s.outputs[(s.place+1)%size:][:size]
	for i, c := range s.forward {
		sum += float64(c*errors[i]) - float64(s.feedback[i]*outputs[i])
	}
	s.remember(s.outputs, sum)
	return sample - sum
}

// remember writes a value at the current place.
//
// Parameters:
//   - values: the list.
//   - value: the value.
func (s *shaped) remember(values []float64, value float64) {
	values[s.place], values[s.place+len(s.forward)] = value, value
}
