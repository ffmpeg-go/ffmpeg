// This file is part of ffmpeg-go.
//
// SoX phaser effect
// Copyright (C) 24 August 1998, Juergen Mueller And Sundry Contributors
//
// This source code is freely redistributable and may be used for
// any purpose.  This copyright notice must be maintained.
// Juergen Mueller And Sundry Contributors are not responsible for
// the consequences of using this software.

// Ported to Go from src/phaser.c in sox_ng 14.9.0.1.

package modulation

import (
	"fmt"
	"math"

	"github.com/avsuite-go/ffmpeg/sox/effect"
)

func init() {
	effect.Register(&effect.Descriptor{Name: "phaser",
		Usage: "[-n|-l|-q] [-s|-t] [gain-in [gain-out [delay [regen [speed [-s|-t]]]]]]", Gain: true, New: newPhaser})
}

// phaser is the effect "phaser". It adds its own output with a variable delay.
type phaser struct {
	modulator
	gainIn, gainOut float64
	delay           float64 // In milliseconds.
	regeneration    float64 // The level of the delayed output.
	speed           float64 // In hertz.
}

// newPhaser makes the effect "phaser".
func newPhaser(args []string) (effect.Effect, error) {
	e := &phaser{}
	args, err := e.options(args)
	if err != nil {
		return nil, err
	}
	a := effect.Arguments{List: args}
	e.gainIn = a.Number("gain-in", .4, -1, 1)
	e.gainOut = a.Number("gain-out", .74, -1, 1)
	e.delay = a.Number("delay", 3, 0, 1000)
	e.regeneration = a.Number("regen", .4, -1, 1)
	e.speed = a.Number("speed", .5, 0, 192000)
	if len(a.List) == 1 {
		if wave := effect.FindName(a.List[0], "-sine", "-triangle"); wave >= 0 {
			e.wave, a.List = wave, nil
		}
	}
	return e, a.Finish()
}

// Start implements [effect.Effect].
func (e *phaser) Start(c *effect.Context) ([]effect.Processor, error) {
	if e.gainIn > 1-float64(e.regeneration*e.regeneration) || e.gainIn/(1-e.regeneration) > 1/e.gainOut {
		c.Warn("the output can be too loud")
	}
	size := int(e.delay * .001 * c.In.Rate)
	if size < 1 {
		return nil, fmt.Errorf("the delay must not be less than %g milliseconds", 1000/c.In.Rate)
	}
	size += e.interpolation // The interpolation needs one or two more samples.
	table, err := e.table(c.In.Rate/e.speed, 1, float64(size), math.Pi/2)
	if err != nil {
		return nil, err
	}
	return effect.PerChannel(c, func(int) effect.Processor {
		return &phaserChannel{phaser: e, context: c, table: table, history: make([]float64, size)}
	}), nil
}

// phaserChannel does the work for one channel.
type phaserChannel struct {
	*phaser
	context  *effect.Context
	table    []float32
	step     int       // The position in the table.
	history  []float64 // The last output samples, as a ring.
	position int       // The place of the last sample.
}

// Flow implements [effect.Processor].
func (p *phaserChannel) Flow(in, out []int32) (int, int, error) {
	n := min(len(in), len(out))
	size := len(p.history)
	for i, v := range in[:n] {
		delay := p.table[p.step]
		whole := int(delay)
		x := delay - float32(whole)
		index := (p.position + whole) % size
		delayed := p.history[index]
		switch p.interpolation {
		case linear:
			delayed = float64(delayed*float64(1-x)) + float64(p.history[(index+1)%size]*float64(x))
		case quadratic:
			delayed = quadraticRead(delayed, p.history[(index+1)%size], p.history[(index+2)%size], float64(x))
		}
		d := float64(float64(v)*p.gainIn) + float64(p.regeneration*delayed)
		if p.step++; p.step == len(p.table) {
			p.step = 0
		}
		if p.position++; p.position == size {
			p.position = 0
		}
		p.history[p.position] = d
		out[i] = effect.Round(d*p.gainOut, &p.context.Clips)
	}
	return n, n, nil
}
