// libSoX effects: Contrast Enhancement and Overdrive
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

// Ported to Go from src/contrast.c and src/overdrive.c in sox_ng 14.9.0.1.

package level

import (
	"math"

	"github.com/avsuite-go/ffmpeg/sox/effect"
)

func init() {
	effect.Register(
		&effect.Descriptor{Name: "contrast", Usage: "[amount(75)]", New: newContrast},
		&effect.Descriptor{Name: "overdrive", Usage: "[gain(20) [color(20)]]", Gain: true, New: newOverdrive},
	)
}

// contrast is the effect "contrast", which makes a sound louder without clipping.
type contrast struct{ amount float64 }

// newContrast makes the effect "contrast".
func newContrast(args []string) (effect.Effect, error) {
	a := effect.Arguments{List: args}
	return contrast{a.Number("amount", 75, 0, 100) / 750}, a.Finish()
}

// Start implements [effect.Effect].
func (e contrast) Start(*effect.Context) ([]effect.Processor, error) {
	return effect.Together(effect.Map(func(in, out []int32) {
		for i, v := range in {
			d := float64(float64(v) * (math.Pi / 2 / effect.Scale))
			out[i] = int32(math.Sin(d+float64(e.amount*math.Sin(d*4))) * effect.MaxSample)
		}
	})), nil
}

// overdrive is the effect "overdrive", which distorts a sound as a guitar amplifier does.
type overdrive struct{ gain, color float64 }

// newOverdrive makes the effect "overdrive".
func newOverdrive(args []string) (effect.Effect, error) {
	a := effect.Arguments{List: args}
	o := overdrive{gain: a.Number("gain", 20, 0, 100), color: a.Number("color", 20, 0, 100) / 200}
	o.gain = effect.FromDecibels(o.gain)
	return o, a.Finish()
}

// Start implements [effect.Effect].
func (o overdrive) Start(c *effect.Context) ([]effect.Processor, error) {
	if o.gain == 1 {
		return nil, nil
	}
	return effect.PerChannel(c, func(int) effect.Processor {
		var lastIn, lastOut float64
		return effect.Map(func(in, out []int32) {
			var clips int64 // SoX does not count them for this effect.
			for i, v := range in {
				dry := float64(v) * (1. / effect.Scale)
				d := float64(dry*o.gain) + o.color
				switch {
				case d < -1:
					d = -2. / 3
				case d > 1:
					d = 2. / 3
				default:
					d -= float64(d * d * d * (1. / 3))
				}
				lastOut = d - lastIn + float64(.995*lastOut)
				if math.Abs(lastOut) < 0x1p-1022 {
					lastOut = 0 // Some processors are very slow with numbers that are smaller than this one.
				}
				lastIn = d
				out[i] = effect.FromFloat(float64(dry*.5)+float64(lastOut*.75), &clips)
			}
		})
	}), nil
}
