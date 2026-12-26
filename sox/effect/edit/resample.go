// libSoX effects: Upsample (zero stuff) and Downsample
// Copyright (c) 2011 robs@users.sourceforge.net
// First version of downsample written 11/2011 by Ulrich Klauer.
// Copyright 2011 Chris Bagwell and SoX Contributors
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

// Ported to Go from src/upsample.c and src/downsample.c in sox_ng 14.9.0.1.

package edit

import "github.com/avsuite-go/ffmpeg/sox/effect"

func init() {
	effect.Register(
		&effect.Descriptor{Name: "upsample", Usage: "[factor(2)]", New: newRateFactor(256, func(factor int, c *effect.Context) effect.Processor {
			c.Out.Rate = c.In.Rate * float64(factor)
			if c.In.Length != effect.UnknownLength {
				c.Out.Length = c.In.Length * int64(factor)
			}
			return &upsample{factor: factor}
		})},
		&effect.Descriptor{Name: "downsample", Usage: "[factor(2)]", New: newRateFactor(16384, func(factor int, c *effect.Context) effect.Processor {
			c.Out.Rate = c.In.Rate / float64(factor)
			if c.In.Length != effect.UnknownLength {
				c.Out.Length = (c.In.Frames() + int64(factor) - 1) / int64(factor) * int64(c.In.Channels)
			}
			return &downsample{factor: factor}
		})},
	)
}

// createResampler makes the processor for a channel, and sets the rate and the length of the output.
type createResampler func(factor int, c *effect.Context) effect.Processor

// rateFactor is an effect that changes the sample rate by an integer factor. It does not filter the sound.
type rateFactor struct {
	factor int
	create createResampler
}

// newRateFactor makes the function New for an effect that changes the sample rate.
//
// Parameters:
//   - limit: the maximum factor.
//   - create: makes the processors.
func newRateFactor(limit float64, create createResampler) func([]string) (effect.Effect, error) {
	return func(args []string) (effect.Effect, error) {
		a := effect.Arguments{List: args}
		return rateFactor{int(a.Number("factor", 2, 1, limit)), create}, a.Finish()
	}
}

// Start implements [effect.Effect].
func (r rateFactor) Start(c *effect.Context) ([]effect.Processor, error) {
	if r.factor == 1 {
		return nil, nil
	}
	c.Out.Precision = c.In.Precision
	return effect.PerChannel(c, func(int) effect.Processor { return r.create(r.factor, c) }), nil
}

// upsample puts zeros after each sample.
type upsample struct {
	factor int
	zeros  int // The number of zeros that remain to be written.
}

// Flow implements [effect.Processor].
func (u *upsample) Flow(in, out []int32) (read, written int, err error) {
	for {
		n := min(u.zeros, len(out)-written)
		clear(out[written:][:n])
		u.zeros -= n
		written += n
		if read == len(in) || written == len(out) {
			return read, written, nil
		}
		out[written] = in[read]
		read++
		written++
		u.zeros = u.factor - 1
	}
}

// downsample keeps one sample and removes the subsequent ones.
type downsample struct {
	factor int
	remove int // The number of samples that remain to be removed.
}

// Flow implements [effect.Processor].
func (d *downsample) Flow(in, out []int32) (read, written int, err error) {
	for {
		n := min(d.remove, len(in)-read)
		d.remove -= n
		read += n
		if read == len(in) || written == len(out) {
			return read, written, nil
		}
		out[written] = in[read]
		read++
		written++
		d.remove = d.factor - 1
	}
}
