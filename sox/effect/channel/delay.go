// libSoX effect: Delay one or more channels
// Copyright (c) 2008 robs@users.sourceforge.net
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

// Ported to Go from src/delay.c in sox_ng 14.9.0.1.

package channel

import (
	"errors"
	"io"
	"math"

	"github.com/avsuite-go/ffmpeg/sox/effect"
)

func init() {
	effect.Register(&effect.Descriptor{Name: "delay", Usage: "{position(=)}", New: newDelay})
}

// delay is the effect "delay". Each channel starts at a different position.
type delay struct{ positions []effect.Position }

// newDelay makes the effect "delay".
func newDelay(args []string) (effect.Effect, error) {
	positions, err := effect.ParsePositions(args, '=')
	return delay{positions}, err
}

// Start implements [effect.Effect].
func (e delay) Start(c *effect.Context) ([]effect.Processor, error) {
	if len(e.positions) > c.In.Channels {
		return nil, errors.New("the input has too few channels")
	}
	starts := make([]int64, c.In.Channels)
	var position, latest int64
	for i, p := range e.positions {
		var err error
		if position, err = p.Resolve(&c.In, position); err != nil {
			return nil, err
		}
		if position == effect.UnknownLength {
			return nil, errors.New("the length of the sound is not known")
		}
		starts[i], latest = position, max(latest, position)
	}
	if latest == 0 {
		return nil, nil
	}
	if latest > math.MaxInt32 {
		return nil, errors.New("the delay is too long")
	}
	c.Out.Precision = c.In.Precision
	if c.In.Length != effect.UnknownLength {
		c.Out.Length = c.In.Length + latest*int64(c.In.Channels)
	}
	return effect.PerChannel(c, func(channel int) effect.Processor {
		return &delayLine{ring: make([]int32, starts[channel]), tail: latest}
	}), nil
}

// delayLine delays one channel.
type delayLine struct {
	ring []int32 // The samples that wait. It starts with silence.
	next int     // The position of the oldest sample.
	tail int64   // The number of samples to write after the end of the input.
}

// Flow implements [effect.Processor].
func (d *delayLine) Flow(in, out []int32) (int, int, error) {
	n := min(len(in), len(out))
	if len(d.ring) == 0 {
		copy(out[:n], in)
		return n, n, nil
	}
	for i, v := range in[:n] {
		out[i], d.ring[d.next] = d.ring[d.next], v
		if d.next++; d.next == len(d.ring) {
			d.next = 0
		}
	}
	return n, n, nil
}

// Drain implements [effect.Drainer]. All channels get the same length.
func (d *delayLine) Drain(out []int32) (int, error) {
	n := int(min(int64(len(out)), d.tail))
	clear(out[:n])
	d.Flow(out[:n:n], out[:n])
	d.tail -= int64(n)
	if d.tail == 0 {
		return n, io.EOF
	}
	return n, nil
}
