// libSoX effect: swap pairs of audio channels
// First version written 01/2012 by Ulrich Klauer.
// Copyright 2012 Chris Bagwell and SoX Contributors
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

// Ported to Go from src/swap.c in sox_ng 14.9.0.1.

package channel

import "github.com/avsuite-go/ffmpeg/sox/effect"

func init() {
	effect.Register(&effect.Descriptor{Name: "swap", New: effect.NoArguments(func() effect.Effect { return swap{} })})
}

// swap is the effect "swap", which exchanges the channels of each pair.
type swap struct{}

// Start implements [effect.Effect].
func (swap) Start(c *effect.Context) ([]effect.Processor, error) {
	channels := c.In.Channels
	if channels < 2 {
		return nil, nil
	}
	c.Out.Precision = c.In.Precision
	return effect.Together(effect.Map(func(in, out []int32) {
		copy(out, in) // The last channel has no partner if the number of channels is odd.
		for ; len(in) >= channels; in, out = in[channels:], out[channels:] {
			for i := 0; i+1 < channels; i += 2 {
				out[i], out[i+1] = in[i+1], in[i]
			}
		}
	})), nil
}
