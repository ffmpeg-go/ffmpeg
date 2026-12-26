// DC shift effect
// Copyright (c) 2000 Chris Ausbrooks <weed@bucket.pp.ualr.edu>
// Copyright (c) 2000 Fabien COELHO <fabien@coelho.net>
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

// Ported to Go from src/dcshift.c in sox_ng 14.9.0.1.

package level

import (
	"errors"
	"math"

	"github.com/avsuite-go/ffmpeg/sox/effect"
)

func init() {
	effect.Register(&effect.Descriptor{Name: "dcshift", Usage: "shift [limiter-gain]", Gain: true, New: newShift})
}

// shift is the effect "dcshift", which adds a constant to the samples.
type shift struct {
	limiter
	amount  float64 // 1 is the full level.
	limited bool
}

// newShift makes the effect "dcshift".
func newShift(args []string) (effect.Effect, error) {
	if len(args) < 1 || len(args) > 2 {
		return nil, effect.ErrUsage
	}
	s := &shift{}
	var err error
	if s.amount, err = effect.ParseNumber("shift", args[0]); err != nil {
		return nil, err
	}
	if math.Abs(s.amount) > 2 {
		return nil, errors.New("the shift must be from -2 to 2")
	}
	if len(args) == 2 {
		if s.gain, err = effect.ParseNumber("gain of the limiter", args[1]); err != nil {
			return nil, err
		}
		s.limited = true
		s.threshold = effect.MaxSample * (1 - (math.Abs(s.amount) - s.gain))
	}
	return s, nil
}

// Start implements [effect.Effect].
func (s *shift) Start(c *effect.Context) ([]effect.Processor, error) {
	if s.amount == 0 {
		return nil, nil
	}
	s.context = c
	return effect.Together(s), nil
}

// Flow implements [effect.Processor].
func (s *shift) Flow(in, out []int32) (int, int, error) {
	n := min(len(in), len(out))
	in, out = in[:n], out[:n]
	if !s.limited {
		for i, v := range in {
			out[i] = effect.Round(float64(s.amount*effect.Scale)+float64(v), &s.context.Clips)
		}
		return n, n, nil
	}
	s.total += int64(n)
	for i, v := range in {
		sample := float64(v)
		switch {
		case sample > s.threshold && s.amount > 0:
			sample = (sample-s.threshold)*s.gain/(effect.MaxSample-s.threshold) + s.threshold + s.amount
			s.limiter.limited++
		case sample < -s.threshold && s.amount < 0:
			sample = (sample+s.threshold)*s.gain/(effect.MaxSample-s.threshold) - s.threshold + s.amount
			s.limiter.limited++
		default:
			sample += float64(s.amount * effect.MaxSample)
		}
		out[i] = effect.Truncate(sample, &s.context.Clips)
	}
	return n, n, nil
}
