// The effect for an encoder or a decoder
//
// This file is part of ffmpeg-go.
//
// ffmpeg-go is free software; you can redistribute it and/or modify
// it under the terms of the GNU General Public License version 2
// as published by the Free Software Foundation.
//
// ffmpeg-go is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU General Public License for more details.

package compander

import (
	"slices"

	"github.com/avsuite-go/ffmpeg/sox/effect"
)

// System makes the stages of an encoder in their order.
//
// Parameters:
//   - rate: the sample rate.
//   - threshold: a factor for the sensitivity of the detectors.
type System func(rate, threshold float64) []Stage

// Register makes a noise reduction system available as an effect.
//
// Parameters:
//   - name: the name of the effect.
//   - system: makes the stages.
func Register(name string, system System) {
	effect.Register(&effect.Descriptor{
		Name: name, Usage: "[-e|-d] [-t threshold]",
		New: func(args []string) (effect.Effect, error) { return newCodec(system, args) },
	})
}

// codec is the effect for a noise reduction system.
type codec struct {
	system    System
	encode    bool
	threshold float64 // The adjustment of the level at which the control starts, in dB.
}

// newCodec makes the effect.
//
// Parameters:
//   - system: makes the stages.
//   - args: the arguments of the effect.
func newCodec(system System, args []string) (effect.Effect, error) {
	c := &codec{system: system}
	a := effect.Arguments{List: args}
	for {
		switch letter, value := a.Option("det:"); letter {
		case 'd':
			c.encode = false
		case 'e':
			c.encode = true
		case 't':
			c.threshold = a.Limited("threshold", value, -100, 100)
		case 0:
			return c, a.Finish()
		}
	}
}

// Start implements [effect.Effect].
func (c *codec) Start(x *effect.Context) ([]effect.Processor, error) {
	threshold := effect.FromDecibels(c.threshold)
	return effect.PerChannel(x, func(int) effect.Processor {
		stages := c.system(x.In.Rate, threshold)
		process := Stage.Encode
		if !c.encode {
			process = Stage.Decode
			slices.Reverse(stages)
		}
		return effect.Map(func(in, out []int32) {
			const unit = float64(FullScale) / (effect.MaxSample + 1)
			for i, sample := range in {
				v := float64(sample) * unit
				for _, stage := range stages {
					v = process(stage, v)
				}
				out[i] = effect.Round(v/unit, &x.Clips)
			}
		})
	}), nil
}
