// This file is part of ffmpeg-go.
//
// August 24, 1998
// Copyright (C) 1998 Juergen Mueller And Sundry Contributors
// minor updates: Martin W. Guy, Dr. Thomas Tensi, 2025-01
//
// This source code is freely redistributable and may be used for
// any purpose.  This copyright notice must be maintained.
// Juergen Mueller And Sundry Contributors are not responsible for
// the consequences of using this software.

// Ported to Go from src/chorus.c in sox_ng 14.9.0.1.

package modulation

import (
	"errors"
	"fmt"
	"io"
	"math"

	"github.com/avsuite-go/ffmpeg/sox/effect"
)

func init() {
	effect.Register(&effect.Descriptor{Name: "chorus",
		Usage: "[-n|-l|-q] [-s|-t] [gain-in [gain-out {delay [decay [speed [depth [-s|-t]]]]}]]", Gain: true, New: newChorus})
}

// chorusScale prevents an overflow when the effect adds many copies.
const chorusScale = 256

// chorus is the effect "chorus". It adds copies with variable delays.
type chorus struct {
	modulator
	gainIn, gainOut float32
	voices          []voice
}

// voice is one copy.
type voice struct {
	modulator
	delay, depth float32 // In seconds.
	decay        float32 // The level.
	speed        float32 // In hertz.
}

// newChorus makes the effect "chorus".
func newChorus(args []string) (effect.Effect, error) {
	e := &chorus{}
	args, err := e.options(args)
	if err != nil {
		return nil, err
	}
	a := effect.Arguments{List: args}
	e.gainIn = float32(a.Number("gain-in", .5, -1, 1))
	e.gainOut = float32(a.Number("gain-out", 1, -1, 1))
	for first := true; first || len(a.List) > 0; first = false {
		remaining := len(a.List)
		v := voice{
			modulator: e.modulator,
			delay:     float32(a.Number("delay", 50, 0, 86400000)),
			decay:     float32(a.Number("decay", .5, -1, 1)),
			speed:     float32(a.Number("speed", .25, 0, 192000)),
			depth:     float32(a.Number("depth", 2, 0, 86400000)),
		}
		v.delay, v.depth = float32(float64(v.delay)/1000), float32(float64(v.depth)/1000)
		if len(a.List) > 0 {
			if wave := effect.FindName(a.List[0], "-sine", "-triangle"); wave >= 0 {
				v.wave, a.List = wave, a.List[1:]
			}
		}
		if remaining > 0 && len(a.List) == remaining {
			break // The next argument is not correct.
		}
		e.voices = append(e.voices, v)
	}
	if err := a.Finish(); err != nil {
		return nil, err
	}
	if len(e.voices) > chorusScale {
		return nil, fmt.Errorf("there can be only %d delays", chorusScale)
	}
	return e, nil
}

// Start implements [effect.Effect].
func (e *chorus) Start(c *effect.Context) ([]effect.Processor, error) {
	rate := c.In.Rate
	tail, volume := 0, e.gainIn
	lines := make([]chorusLine, len(e.voices))
	for i, v := range e.voices {
		length := math.Ceil(float64(v.delay+v.depth) * rate)
		if length < 1 {
			return nil, fmt.Errorf("a delay must not be less than %g milliseconds", 1000/rate)
		}
		if length > math.MaxInt32 {
			return nil, errors.New("a delay is too long")
		}
		table, err := v.table(rate/float64(v.speed)+.5, float64(v.delay)*rate, float64(v.delay+v.depth)*rate, 3*math.Pi/2)
		if err != nil {
			return nil, err
		}
		// The interpolation needs one or two more samples.
		lines[i] = chorusLine{interpolation: e.interpolation, table: table, decay: v.decay, length: int(length) + e.interpolation}
		tail = max(tail, lines[i].length)
		volume += v.decay
	}
	if volume*e.gainOut > 1 {
		c.Warn("the output can be too loud. A safe value for gain-out is %g", math.Abs(1/float64(volume)))
	}
	if c.In.Length != effect.UnknownLength {
		c.Out.Length = c.In.Length + int64(tail)*int64(c.In.Channels)
	}
	return effect.PerChannel(c, func(int) effect.Processor {
		p := &chorusChannel{chorus: e, context: c, tail: tail, lines: append([]chorusLine(nil), lines...)}
		for i := range p.lines {
			p.lines[i].samples = make([]int32, p.lines[i].length)
		}
		return p
	}), nil
}

// chorusLine is the delay line of one copy.
type chorusLine struct {
	interpolation int
	length        int
	samples       []int32
	position      int // The place for the next sample.
	table         []float32
	step          int // The position in the table.
	decay         float32
}

// next writes a sample to the line and returns an earlier one.
//
// Parameters:
//   - in: the sample.
func (l *chorusLine) next(in int32) int32 {
	delay := float64(l.table[l.step])
	whole := int(delay)
	at := func(more int) float64 {
		i := l.position - whole - more
		for i < 0 {
			i += l.length
		}
		return float64(l.samples[i])
	}
	var v int32
	x := delay - float64(whole)
	switch l.interpolation {
	case nearest:
		v = int32(at(0))
	case linear:
		v = int32(float64(at(0)*(1-x)) + float64(at(1)*x))
	case quadratic:
		v = int32(quadraticRead(at(0), at(1), at(2), x))
	}
	l.samples[l.position] = in
	if l.position++; l.position == l.length {
		l.position = 0
	}
	if l.step++; l.step == len(l.table) {
		l.step = 0
	}
	return v
}

// chorusChannel adds the copies to one channel.
type chorusChannel struct {
	*chorus
	context *effect.Context
	lines   []chorusLine
	tail    int // The number of samples after the end of the input.
}

// next calculates one output sample.
//
// Parameters:
//   - v: the input sample.
func (p *chorusChannel) next(v int32) int32 {
	in := v / chorusScale
	// As in SoX, the sum loses its fraction after each addition.
	sum := int32(float32(in) * p.gainIn)
	for i := range p.lines {
		l := &p.lines[i]
		sum = int32(float32(sum) + float32(float32(l.next(in))*l.decay))
	}
	return effect.Round(float64(float32(sum)*p.gainOut*chorusScale), &p.context.Clips)
}

// Flow implements [effect.Processor].
func (p *chorusChannel) Flow(in, out []int32) (int, int, error) {
	n := min(len(in), len(out))
	for i, v := range in[:n] {
		out[i] = p.next(v)
	}
	return n, n, nil
}

// Drain implements [effect.Drainer].
func (p *chorusChannel) Drain(out []int32) (int, error) {
	n := min(len(out), p.tail)
	for i := range out[:n] {
		out[i] = p.next(0)
	}
	if p.tail -= n; p.tail == 0 {
		return n, io.EOF
	}
	return n, nil
}
