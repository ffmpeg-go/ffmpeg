// SoX Effects chain
// Copyright (c) 2007 robs@users.sourceforge.net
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

// Ported to Go from src/effects.c in sox_ng 14.9.0.1.

package effect

import (
	"errors"
	"fmt"
	"io"
)

// defaultBufferSize is the usual number of samples in the buffer after each effect.
const defaultBufferSize = 8192

// Config contains the properties of a chain that are not a part of the sound.
type Config struct {
	// BufferSize is the number of samples in the buffer after each effect. Zero selects 8192, as in SoX.
	BufferSize int

	// Wanted is the signal at the end of the chain. Effects such as "channels" use it if the user gives no value. The
	// chain does not convert the output to it.
	Wanted Signal

	// Warn gets the messages of the effects. It can be nil.
	Warn func(message string)

	// Report gets the text that is the result of effects such as "stats". It can be nil.
	Report io.Writer
}

// Reader is a source of samples.
type Reader interface {
	// ReadSamples writes samples to a buffer and returns their number, which must be a multiple of the number of
	// channels. At the end, the error is [io.EOF].
	ReadSamples(buffer []int32) (int, error)
}

// Writer is a destination for samples.
type Writer interface {
	// WriteSamples gets samples. The slice is valid only during the call.
	WriteSamples(samples []int32) error
}

// Chain is a list of effects. Each one gets the output of the one before it. Use a chain for only one sound.
type Chain struct {
	config Config
	signal Signal
	stages []*stage
	random Random

	// swap is the space for samples that must go to a different order.
	swap []int32
}

// stage is an effect in a chain with the buffer for its output.
//
// If the next stage has one processor for each channel, the buffer has one equal part for each channel. If not, the
// samples of the channels follow each other. begin and end count the samples of all channels.
type stage struct {
	*Context
	processors []Processor
	buffer     []int32
	begin, end int
}

// NewChain makes a chain without effects.
//
// Parameters:
//   - in: the properties of the input. If Precision is zero, it becomes 32.
//   - config: the other properties.
func NewChain(in Signal, config Config) (*Chain, error) {
	if !(in.Rate > 0) || in.Channels < 1 {
		return nil, fmt.Errorf("a rate of %g Hz with %d channels is not possible", in.Rate, in.Channels)
	}
	if in.Precision == 0 {
		in.Precision = 32
	}
	if config.BufferSize == 0 {
		config.BufferSize = defaultBufferSize
	}
	if config.BufferSize < in.Channels {
		return nil, fmt.Errorf("a buffer of %d samples is too small", config.BufferSize)
	}
	return &Chain{config: config, signal: in}, nil
}

// Signal returns the properties of the sound after the last effect.
func (c *Chain) Signal() Signal { return c.signal }

// Clips returns the number of samples that were too large in all effects.
func (c *Chain) Clips() int64 {
	var sum int64
	for _, s := range c.stages {
		sum += s.Clips
	}
	return sum
}

// Add puts an effect at the end of the chain.
//
// Parameters:
//   - name: the name of the effect in SoX.
//   - args: the arguments, as on the command line of SoX.
func (c *Chain) Add(name string, args ...string) error {
	d := Find(name)
	if d == nil {
		return fmt.Errorf("the effect %q does not exist", name)
	}
	e, err := d.New(args)
	if errors.Is(err, ErrUsage) {
		return fmt.Errorf("%s: %w. Usage: %s %s", name, err, name, d.Usage)
	}
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}

	context := &Context{
		In: c.signal, Out: c.signal, Wanted: c.config.Wanted, Report: c.config.Report, Random: &c.random,
		name: name, warn: c.config.Warn,
	}
	if context.Report == nil {
		context.Report = io.Discard
	}
	context.Out.Precision = 32
	if d.Gain {
		context.Out.Headroom = nil
	}
	processors, err := e.Start(context)
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	if len(processors) == 0 {
		return nil
	}
	in, out := &context.In, &context.Out
	if out.Channels > c.config.BufferSize {
		return fmt.Errorf("%s: %d channels are too many for the buffer", name, out.Channels)
	}
	if !context.keepLength && out.Length == in.Length && in.Length != UnknownLength {
		out.Length = in.Length / int64(in.Channels) * int64(out.Channels)
		if out.Rate != in.Rate {
			out.Length = int64(float64(float64(out.Length)/in.Rate*out.Rate) + .5)
		}
	}
	c.signal = *out
	c.stages = append(c.stages, &stage{Context: context, processors: processors})
	return nil
}

// Run sends all samples of a source through the effects. Call it only one time for each chain.
//
// Parameters:
//   - source: the input.
//   - destination: gets the output.
func (c *Chain) Run(source Reader, destination Writer) error {
	first := &stage{Context: &Context{name: "input"}, processors: Together(&input{source})}
	first.Out.Channels = c.signal.Channels
	if len(c.stages) > 0 {
		first.Out.Channels = c.stages[0].In.Channels
	}
	last := &stage{Context: &Context{name: "output"}, processors: Together(output{destination})}
	last.In.Channels, last.Out.Channels = c.signal.Channels, c.signal.Channels

	stages := append(append([]*stage{first}, c.stages...), last)
	for _, s := range stages {
		s.buffer = make([]int32, c.config.BufferSize)
	}
	c.swap = make([]int32, c.config.BufferSize)
	err := c.run(stages)
	for _, s := range c.stages {
		for _, p := range s.processors {
			if p, ok := p.(Stopper); ok {
				err = errors.Join(err, p.Stop())
			}
		}
	}
	return err
}

// run moves samples through the stages until the last one has all of them.
//
// Parameters:
//   - stages: the source, the effects and the destination.
func (c *Chain) run(stages []*stage) error {
	last := len(stages) - 1
	source := 0 // The first stage that can still have output. The stages before it are complete.
	draining := true
	for i := last; source <= last; {
		s := stages[i]
		pending := s.end - s.begin
		hasInput := i > 0 // Also with an empty buffer, as in SoX.
		if i == source && (draining || !hasInput) {
			more, err := c.move(stages, i, true)
			if err != nil {
				return err
			}
			if !more {
				source++
				draining = false
			}
		} else if hasInput {
			more, err := c.move(stages, i, false)
			if err != nil {
				return err
			}
			if !more {
				if i == last {
					return nil
				}
				source, draining = i, true
			}
		}
		switch {
		case s.end-s.begin > pending:
			i++
		case i == source:
			draining = true
		case i < source:
			i = source
		default:
			i--
		}
	}
	return nil
}

// move calls the processors of a stage one time. It returns false if the stage has no more output, or if it needs no
// more input.
//
// Parameters:
//   - stages: all stages.
//   - i: the number of the stage.
//   - drain: true if there is no more input.
func (c *Chain) move(stages []*stage, i int, drain bool) (more bool, err error) {
	s := stages[i]
	parts := len(s.processors)
	next := 1 // The number of parts in the output buffer.
	if i+1 < len(stages) {
		next = len(stages[i+1].processors)
	}
	// If the order of the samples changes, the processors write to the other buffer first.
	out, change := s.buffer, (parts == 1) != (next == 1)
	if change {
		out = c.swap
	}
	size := len(s.buffer) / parts
	free := (len(s.buffer) - s.end) / parts
	if parts == 1 {
		free -= free % s.Out.Channels
	}
	var input *stage
	if !drain {
		input = stages[i-1]
	}

	var read, written int
	more = true
	for n, p := range s.processors {
		to := out[n*size+s.end/parts:][:free]
		var r, w int
		var err error
		if drain {
			if d, ok := p.(Drainer); ok {
				w, err = d.Drain(to)
			} else {
				err = io.EOF
			}
		} else {
			from := input.buffer[n*size+input.begin/parts:][:(input.end-input.begin)/parts]
			if parts == 1 {
				from = from[:len(from)-len(from)%s.In.Channels]
			}
			r, w, err = p.Flow(from, to)
		}
		if err != nil && err != io.EOF {
			return false, fmt.Errorf("%s: %w", s.name, err)
		}
		more = more && err == nil
		if n > 0 && (r != read || w != written) {
			return false, fmt.Errorf("%s: the channels have different numbers of samples", s.name)
		}
		read, written = r, w
	}
	if parts == 1 && written%s.Out.Channels != 0 {
		return false, fmt.Errorf("%s: the last frame is not complete", s.name)
	}
	read, written = read*parts, written*parts

	if change && parts == 1 {
		split(s.buffer, s.end/next, len(s.buffer)/next, out[s.end:][:written], next)
	} else if change {
		join(s.buffer[s.end:][:written], out, s.end/parts, size, parts)
	}
	s.end += written
	if input != nil {
		if input.begin += read; input.begin == input.end {
			input.begin, input.end = 0, 0
		}
	}
	return more && (!drain || written > 0), nil
}

// split moves samples from one list to a buffer with one part for each channel.
//
// Parameters:
//   - dst: the buffer.
//   - offset: the position of the first sample in each part.
//   - size: the number of samples in each part.
//   - src: the samples of all channels.
//   - channels: the number of channels.
func split(dst []int32, offset, size int, src []int32, channels int) {
	for c := range channels {
		part := dst[c*size+offset:][:len(src)/channels]
		for i := range part {
			part[i] = src[i*channels+c]
		}
	}
}

// join is the opposite of [split].
//
// Parameters: refer to split.
func join(dst, src []int32, offset, size, channels int) {
	for c := range channels {
		part := src[c*size+offset:][:len(dst)/channels]
		for i, v := range part {
			dst[i*channels+c] = v
		}
	}
}

// input is the first stage. It gets the samples from the source.
type input struct{ source Reader }

// Flow implements [Processor]. The chain does not call it.
func (*input) Flow([]int32, []int32) (int, int, error) { return 0, 0, io.EOF }

// Drain implements [Drainer].
func (p *input) Drain(out []int32) (int, error) {
	for {
		n, err := p.source.ReadSamples(out)
		if n > 0 || err != nil {
			return n, err
		}
	}
}

// output is the last stage. It gives the samples to the destination.
type output struct{ destination Writer }

// Flow implements [Processor].
func (p output) Flow(in, _ []int32) (int, int, error) {
	if len(in) == 0 {
		return 0, 0, nil
	}
	return len(in), 0, p.destination.WriteSamples(in)
}
