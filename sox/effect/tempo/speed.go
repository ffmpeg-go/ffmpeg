// libSoX Effect: Adjust the audio speed (pitch and tempo together)
// Copyright (c) 2006,8 robs@users.sourceforge.net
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

// Ported to Go from src/speed.c in sox_ng 14.9.0.1.

// Package tempo has the effects that change the speed, the pitch or the sample rate of a sound.
package tempo

import (
	"errors"
	"math"

	"github.com/avsuite-go/ffmpeg/sox/effect"
)

func init() {
	effect.Register(&effect.Descriptor{Name: "speed", Usage: "factor[c]", New: newSpeed})
}

// speed is the effect "speed". It changes only the sample rate. A subsequent effect "rate" then changes the samples.
type speed struct{ factor float64 }

// newSpeed makes the effect "speed".
func newSpeed(args []string) (effect.Effect, error) {
	if len(args) != 1 {
		return nil, effect.ErrUsage
	}
	factor, rest, ok := effect.ScanNumber(args[0])
	switch {
	case ok && rest == "c": // The unit is 1/100 of a semitone.
		factor = math.Pow(2, factor/1200)
	case !ok || rest != "":
		return nil, effect.ErrUsage
	}
	if !(factor > 0) || math.IsInf(factor, 0) {
		return nil, errors.New("the factor must be more than zero")
	}
	return speed{factor}, nil
}

// Start implements [effect.Effect].
func (e speed) Start(c *effect.Context) ([]effect.Processor, error) {
	if e.factor == 1 {
		return nil, nil
	}
	c.Out.Precision = c.In.Precision
	c.Out.Rate = c.In.Rate * e.factor
	c.KeepLength()
	return effect.Together(effect.Map(func(in, out []int32) { copy(out, in) })), nil
}
