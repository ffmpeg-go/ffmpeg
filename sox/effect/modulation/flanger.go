// libSoX effect: Stereo Flanger
// Copyright (c) 2006 robs@users.sourceforge.net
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

// Ported to Go from src/flanger.c in sox_ng 14.9.0.1.

package modulation

import (
	"math"
	"strings"

	"github.com/avsuite-go/ffmpeg/sox/effect"
)

func init() {
	effect.Register(&effect.Descriptor{Name: "flanger",
		Usage: "[-n|-l|-q] [-s|-t] [delay [depth [regen [width [speed [shape [phase [interp]]]]]]]]", New: newFlanger})
}

// flanger is the effect "flanger". It adds one copy with a variable delay. The oscillator can have a different phase in
// each channel.
type flanger struct {
	modulator
	delay, depth float64 // In seconds.
	regeneration float64 // The part of the delayed sound that goes back to the input.
	width        float64 // The level of the delayed sound.
	speed        float64 // In hertz.
	phase        float64 // The difference between two channels. 1 is a full cycle.

	context  *effect.Context
	gainIn   float64
	table    []float32
	step     int              // The position in the table.
	size     int              // The length of each delay line.
	position int              // The place of the last sample in the delay lines.
	channels []flangerChannel // One for each channel.
}

// flangerChannel has the delay line of one channel.
type flangerChannel struct {
	samples []float64
	last    float64 // The last sample from the delay line.
	phase   int     // The distance from the first channel in the table.
}

// newFlanger makes the effect "flanger".
func newFlanger(args []string) (effect.Effect, error) {
	e := &flanger{modulator: modulator{interpolation: linear}}
	args, err := e.options(args)
	if err != nil {
		return nil, err
	}
	a := effect.Arguments{List: args}
	e.delay = a.Number("delay", 0, 0, 1000) / 1000
	e.depth = a.Number("depth", 2, 0, 1000) / 1000
	e.regeneration = a.Number("regen", 0, -100, 100) / 100
	if len(a.List) > 0 && strings.EqualFold(a.List[0], "inf") {
		e.width, a.List = math.Inf(1), a.List[1:] // Only the delayed sound remains.
	} else {
		e.width = a.Number("width", 71, 0, math.MaxFloat64) / 100
	}
	e.speed = a.Number("speed", .5, 0, 192000)
	if len(a.List) > 0 {
		if wave := effect.FindName(a.List[0], "sine", "triangle"); wave >= 0 {
			e.wave, a.List = wave, a.List[1:]
		}
	}
	e.phase = a.Number("phase", 25, 0, 100) / 100
	if len(a.List) > 0 {
		if found := effect.FindName(a.List[0], "none", "linear", "quadratic"); found >= 0 {
			e.interpolation, a.List = found, a.List[1:]
		}
	}
	return e, a.Finish()
}

// Start implements [effect.Effect].
func (e *flanger) Start(c *effect.Context) ([]effect.Processor, error) {
	e.context = c
	if math.IsInf(e.width, 1) {
		e.gainIn, e.width = 0, 1
	} else {
		e.gainIn, e.width = 1/(1+e.width), e.width/(1+e.width)
	}
	e.width *= 1 - math.Abs(e.regeneration)

	rate := c.In.Rate
	var err error
	if e.table, err = e.modulator.table(rate/e.speed+.5, e.delay*rate, (e.delay+e.depth)*rate, 3*math.Pi/2); err != nil {
		return nil, err
	}
	e.size = int(math.Ceil((e.delay+e.depth)*rate)) + 2
	e.channels = make([]flangerChannel, c.In.Channels)
	for i := range e.channels {
		phase := int(float64(float64(i*len(e.table))*e.phase) + .5)
		e.channels[i] = flangerChannel{samples: make([]float64, e.size), phase: phase % len(e.table)}
	}
	return effect.Together(e), nil
}

// Flow implements [effect.Processor].
func (e *flanger) Flow(in, out []int32) (int, int, error) {
	n := min(len(in), len(out)) / len(e.channels) * len(e.channels)
	for start := 0; start < n; start += len(e.channels) {
		if e.position--; e.position < 0 {
			e.position = e.size - 1
		}
		for i := range e.channels {
			c := &e.channels[i]
			step := e.step + c.phase
			if step >= len(e.table) {
				step -= len(e.table)
			}
			v := float64(in[start+i])
			c.samples[e.position] = v + float64(c.last*e.regeneration)
			c.last = e.read(c.samples, e.table[step])
			out[start+i] = effect.Round(float64(v*e.gainIn)+float64(c.last*e.width), &e.context.Clips)
		}
		if e.step++; e.step == len(e.table) {
			e.step = 0
		}
	}
	return n, n, nil
}

// read returns a sample from a delay line.
//
// Parameters:
//   - samples: the delay line.
//   - delay: the delay in samples.
func (e *flanger) read(samples []float64, delay float32) float64 {
	whole := int(delay)
	x := float64(delay) - float64(whole)
	at := func(more int) float64 {
		i := e.position + whole + more
		if i >= len(samples) {
			i -= len(samples)
		}
		return samples[i]
	}
	switch e.interpolation {
	case linear:
		first := at(0)
		return first + float64((at(1)-first)*x)
	case quadratic:
		return quadraticRead(at(0), at(1), at(2), x)
	}
	return at(0)
}
