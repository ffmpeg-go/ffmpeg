// This file is part of ffmpeg-go.
//
// libSoX Echo effect             August 24, 1998
//
// Copyright (C) 1998 Juergen Mueller And Sundry Contributors
//
// This source code is freely redistributable and may be used for
// any purpose.  This copyright notice must be maintained.
// Juergen Mueller And Sundry Contributors are not responsible for
// the consequences of using this software.

// Ported to Go from src/echo.c and src/echos.c in sox_ng 14.9.0.1.

// Package echo has the effects that add delayed copies to a sound.
package echo

import (
	"errors"
	"fmt"
	"io"
	"math"

	"github.com/avsuite-go/ffmpeg/sox/effect"
)

func init() {
	const usage = "gain-in gain-out <delay decay>"
	effect.Register(
		&effect.Descriptor{Name: "echo", Usage: usage, Gain: true, New: newEcho(echo{create: newParallel})},
		&effect.Descriptor{Name: "echos", Usage: usage, Gain: true, New: newEcho(echo{create: newSeries, serial: true})},
	)
}

// echo is the effects "echo" and "echos". They are different only in the source of each copy.
type echo struct {
	gainIn, gainOut float32
	delays          []float32 // In milliseconds.
	decays          []float32 // The level of each copy.
	serial          bool      // Each copy follows the one before it.
	create          func(lengths []int) copies
}

// copies makes the delayed copies of a sound.
type copies interface {
	// next returns the subsequent samples of each copy. The slices are valid until the next call.
	next(in []float32) [][]float32
}

// newEcho makes the function New for an effect.
//
// Parameters:
//   - base: the effect without its arguments.
func newEcho(base echo) func([]string) (effect.Effect, error) {
	return func(args []string) (effect.Effect, error) {
		if len(args) < 4 || len(args)%2 != 0 {
			return nil, effect.ErrUsage
		}
		e := base
		numbers := make([]float32, len(args))
		for i, text := range args {
			value, err := effect.ParseNumber("value", text)
			if err != nil {
				return nil, err
			}
			numbers[i] = float32(value)
		}
		e.gainIn, e.gainOut = numbers[0], numbers[1]
		for i := 2; i < len(numbers); i += 2 {
			delay, decay := numbers[i], numbers[i+1]
			if delay < 0 {
				return nil, errors.New("a delay must not be negative")
			}
			if e.serial && (decay < 0 || decay > 1) {
				return nil, errors.New("a decay must be from 0 to 1")
			}
			e.delays, e.decays = append(e.delays, delay), append(e.decays, decay)
		}
		return e, nil
	}
}

// Start implements [effect.Effect].
func (e echo) Start(c *effect.Context) ([]effect.Processor, error) {
	lengths := make([]int, len(e.delays))
	tail, volume := 0, e.gainIn
	for i, delay := range e.delays {
		length := float64(delay) * c.In.Rate / 1000
		if length > math.MaxInt32 {
			return nil, errors.New("a delay is too long")
		}
		lengths[i] = int(length)
		if e.serial {
			if lengths[i] < 1 {
				return nil, fmt.Errorf("a delay must not be less than %g milliseconds", 1000/c.In.Rate)
			}
			tail += lengths[i]
		} else {
			tail = max(tail, lengths[i])
		}
		volume += e.decays[i]
	}
	if math.Abs(float64(volume*e.gainOut)) > 1 {
		c.Warn("the output can be too loud. A safe value for gain-out is %g", math.Abs(1/float64(volume)))
	}
	if c.In.Length != effect.UnknownLength {
		c.Out.Length = c.In.Length + int64(tail)*int64(c.In.Channels)
	}
	return effect.PerChannel(c, func(int) effect.Processor {
		return &adder{echo: e, context: c, copies: e.create(lengths), tail: tail}
	}), nil
}

// adder adds the copies to one channel.
type adder struct {
	echo
	context *effect.Context
	copies  copies
	tail    int // The number of samples after the end of the input.
	in, sum []float32
}

// Flow implements [effect.Processor].
func (a *adder) Flow(in, out []int32) (int, int, error) {
	n := min(len(in), len(out))
	a.resize(n)
	for i, v := range in[:n] {
		a.in[i] = float32(v)
	}
	a.add(out[:n])
	return n, n, nil
}

// Drain implements [effect.Drainer].
func (a *adder) Drain(out []int32) (int, error) {
	n := min(len(out), a.tail)
	a.resize(n)
	clear(a.in)
	a.add(out[:n])
	if a.tail -= n; a.tail == 0 {
		return n, io.EOF
	}
	return n, nil
}

// resize sets the number of samples in the buffers.
//
// Parameters:
//   - n: the number of samples.
func (a *adder) resize(n int) {
	if cap(a.in) < n {
		a.in, a.sum = make([]float32, n), make([]float32, n)
	}
	a.in, a.sum = a.in[:n], a.sum[:n]
}

// add mixes the field in with its copies.
//
// Parameters:
//   - out: the destination.
func (a *adder) add(out []int32) {
	for i, v := range a.in {
		a.sum[i] = v * a.gainIn
	}
	for i, samples := range a.copies.next(a.in) {
		decay := a.decays[i]
		sum := a.sum[:len(samples)]
		for j, v := range samples {
			sum[j] += float32(v * decay)
		}
	}
	for i, v := range a.sum {
		out[i] = effect.Round(float64(v*a.gainOut), &a.context.Clips)
	}
}

// line keeps the last samples of a sound.
type line struct {
	samples []float32
	length  int // The number of samples to keep.
}

// newLine makes a line that contains silence.
//
// Parameters:
//   - length: the number of samples to keep.
func newLine(length int) line { return line{make([]float32, length), length} }

// extend adds space for samples at the end and returns it. The last samples before the space stay available.
//
// Parameters:
//   - n: the number of samples.
func (l *line) extend(n int) []float32 {
	if len(l.samples)+n > cap(l.samples) {
		// The new space is large, thus the samples move only after many calls.
		old := l.samples[len(l.samples)-l.length:]
		if needed := 2 * (l.length + n); cap(l.samples) < needed {
			l.samples = make([]float32, 0, needed)
		}
		l.samples = append(l.samples[:0], old...)
	}
	l.samples = l.samples[:len(l.samples)+n]
	return l.samples[len(l.samples)-n:]
}

// delayed returns samples from an earlier time than the last samples.
//
// Parameters:
//   - n: the number of samples.
//   - delay: the distance to the last samples.
func (l *line) delayed(n, delay int) []float32 {
	end := len(l.samples) - delay
	return l.samples[end-n : end]
}

// parallel delays the input directly for each copy.
type parallel struct {
	line
	delays []int
	list   [][]float32
}

// newParallel makes the copies of the effect "echo".
//
// Parameters:
//   - lengths: the delays in samples.
func newParallel(lengths []int) copies {
	p := &parallel{list: make([][]float32, len(lengths))}
	for _, n := range lengths {
		p.length = max(p.length, n)
	}
	for _, n := range lengths {
		if n == 0 {
			n = p.length // As in SoX, a copy without a delay follows the last copy, if there is one.
		}
		p.delays = append(p.delays, n)
	}
	p.line = newLine(p.length)
	return p
}

// next implements copies.
func (p *parallel) next(in []float32) [][]float32 {
	copy(p.extend(len(in)), in)
	for i, delay := range p.delays {
		p.list[i] = p.delayed(len(in), delay)
	}
	return p.list
}

// series delays the sum of the input and the copy before this one.
type series struct {
	lines []line
	list  [][]float32
}

// newSeries makes the copies of the effect "echos".
//
// Parameters:
//   - lengths: the delays in samples.
func newSeries(lengths []int) copies {
	s := &series{list: make([][]float32, len(lengths))}
	for _, n := range lengths {
		s.lines = append(s.lines, newLine(n))
	}
	return s
}

// next implements copies.
func (s *series) next(in []float32) [][]float32 {
	for i := range s.lines {
		l := &s.lines[i]
		space := l.extend(len(in))
		copy(space, in)
		if i > 0 {
			for j, v := range s.list[i-1] {
				space[j] += v
			}
		}
		s.list[i] = l.delayed(len(in), l.length)
	}
	return s.list
}
