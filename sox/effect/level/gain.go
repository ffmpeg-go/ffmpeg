// libSoX effects: gain and norm
// Copyright (c) 2008-9 robs@users.sourceforge.net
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

// Ported to Go from src/gain.c in sox_ng 14.9.0.1.

// Package level has the effects that change the level of a sound.
package level

import (
	"errors"
	"fmt"
	"io"
	"math"

	"github.com/avsuite-go/ffmpeg/sox/effect"
	"github.com/avsuite-go/ffmpeg/sox/internal/spool"
)

func init() {
	effect.Register(
		&effect.Descriptor{Name: "gain", Usage: "[-e|-b|-B|-r] [-n] [-l|-h] [gain-dB]", Gain: true, New: newGain},
		&effect.Descriptor{Name: "norm", Usage: "[level-dB(0)]", Gain: true, New: func(args []string) (effect.Effect, error) {
			if len(args) > 1 {
				return nil, effect.ErrUsage
			}
			return newGain(append([]string{"-n"}, args...))
		}},
	)
}

// gain is the effect "gain". For most options, it reads the full sound before it writes the first sample.
type gain struct {
	equalize      bool // Give all channels the same peak.
	balance       bool // Give all channels the same mean power.
	balanceNoClip bool // The same, but prevent clipping.
	restore       bool // Use the reserve that "gain -h" made.
	headroom      bool // Make a reserve for the subsequent effects.
	normalize     bool // Set the peak to the full level.
	limit         bool

	factor  float64 // The gain from the user. Subsequent effects decrease it if headroom is true.
	reclaim float64 // The maximum gain for the option restore.
	curve   float64 // The strength of the limiter.

	context  *effect.Context
	channels []*gainChannel
	ready    bool // True if the factors of the channels are known.
}

// newGain makes the effect "gain".
func newGain(args []string) (effect.Effect, error) {
	g := &gain{}
	flags := map[rune]*bool{'n': &g.normalize, 'e': &g.equalize, 'B': &g.balance, 'b': &g.balanceNoClip, 'r': &g.restore,
		'h': &g.headroom, 'l': &g.limit}
	for len(args) > 0 && len(args[0]) > 1 && args[0][0] == '-' && args[0][1] != '.' && (args[0][1] < '0' || args[0][1] > '9') {
		for _, letter := range args[0][1:] {
			if flags[letter] == nil {
				return nil, effect.ErrUsage
			}
			*flags[letter] = true
		}
		args = args[1:]
	}
	modes := 0
	for _, on := range []bool{g.equalize, g.balance, g.balanceNoClip, g.restore} {
		if on {
			modes++
		}
	}
	switch {
	case modes > 1:
		return nil, errors.New("use only one of the options -e, -B, -b and -r")
	case g.normalize && g.restore:
		return nil, errors.New("use only one of the options -n and -r")
	case g.limit && g.headroom:
		return nil, errors.New("use only one of the options -l and -h")
	}
	a := effect.Arguments{List: args}
	g.factor = effect.FromDecibels(a.Number("gain", 0, -math.MaxFloat64, math.MaxFloat64))
	return g, a.Finish()
}

// scans tells if the gain depends on the full sound.
func (g *gain) scans() bool {
	return g.normalize || g.equalize || g.balance || g.balanceNoClip || g.restore
}

// Start implements [effect.Effect].
func (g *gain) Start(c *effect.Context) ([]effect.Processor, error) {
	g.context = c
	if g.restore {
		if c.In.Headroom == nil || *c.In.Headroom >= 1 {
			return nil, errors.New("there is no reserve from an earlier effect \"gain -h\"")
		}
		g.reclaim = 1 / *c.In.Headroom
	}
	if g.headroom {
		c.Out.Headroom = &g.factor
	}
	if g.limit {
		g.curve = (1 - 1/g.factor) * (1. / effect.MaxSample)
	} else if g.factor == math.Floor(g.factor) && !g.scans() {
		c.Out.Precision = c.In.Precision
	}
	if !g.scans() {
		return effect.Together(effect.Map(func(in, out []int32) { g.apply(in, out, g.factor) })), nil
	}
	count := 1
	if g.equalize || g.balance || g.balanceNoClip {
		count = c.In.Channels
	}
	processors := make([]effect.Processor, count)
	for i := range processors {
		channel := &gainChannel{gain: g, low: -1, high: 1}
		g.channels = append(g.channels, channel)
		processors[i] = channel
	}
	return processors, nil
}

// apply multiplies samples with a factor. With the option limit, a curve keeps the result below the full level.
//
// Parameters:
//   - in: the samples.
//   - out: the destination, which can be the same slice.
//   - factor: the factor.
func (g *gain) apply(in, out []int32, factor float64) {
	if !g.limit {
		for i, v := range in {
			out[i] = effect.Round(float64(v)*factor, &g.context.Clips)
		}
		return
	}
	for i, v := range in {
		switch d := float64(v) * factor; {
		case d < 0:
			out[i] = int32(1/(1/d-g.curve) - .5)
		case d > 0:
			out[i] = int32(1/(1/d+g.curve) + .5)
		default:
			out[i] = 0
		}
	}
}

// calculate sets the factors of all channels.
func (g *gain) calculate() {
	var maxPeak, maxRMS float64
	switch {
	case g.balance || g.balanceNoClip:
		for _, c := range g.channels {
			maxRMS = max(maxRMS, c.rms())
		}
		for _, c := range g.channels {
			c.factor = 1
			if rms := c.rms(); rms != 0 {
				c.factor = maxRMS / rms
			}
			maxPeak = max(maxPeak, c.factor*c.peak())
			c.factor *= g.factor
		}
		if g.normalize || g.balanceNoClip && maxPeak > 1 {
			for _, c := range g.channels {
				c.factor /= maxPeak
			}
		}
	case g.equalize && !g.normalize:
		for _, c := range g.channels {
			maxPeak = max(maxPeak, c.peak())
		}
		for _, c := range g.channels {
			c.factor = g.factor / c.peak() * maxPeak
		}
	default:
		for _, c := range g.channels {
			c.factor = min(effect.MaxSample/float64(c.high), effect.MinSample/float64(c.low))
			if g.restore {
				if g.reclaim > c.factor {
					g.context.Warn("%.3g dB of the reserve remain", 20*math.Log10(g.reclaim/c.factor))
				}
				c.factor = min(c.factor, g.reclaim)
			}
			c.factor *= g.factor
		}
	}
}

// gainChannel measures the samples of one channel, or of all channels, and keeps them.
type gainChannel struct {
	*gain
	samples   spool.Spool
	position  int64
	low, high int32
	power     float64 // The sum of the squares.
	factor    float64
}

// peak returns the maximum level. 1 is the full level.
func (g *gainChannel) peak() float64 {
	return max(float64(g.high)/effect.MaxSample, float64(g.low)/effect.MinSample)
}

// rms returns the square root of the mean power.
func (g *gainChannel) rms() float64 { return math.Sqrt(g.power / float64(g.samples.Len())) }

// Flow implements [effect.Processor].
func (g *gainChannel) Flow(in, _ []int32) (int, int, error) {
	for _, v := range in {
		g.low, g.high = min(g.low, v), max(g.high, v)
	}
	if g.balance || g.balanceNoClip {
		for _, v := range in {
			d := float64(v) * (1. / effect.Scale)
			g.power += float64(d * d)
		}
	}
	if err := g.samples.Append(in); err != nil {
		return 0, 0, fmt.Errorf("cannot keep the samples: %w", err)
	}
	return len(in), 0, nil
}

// Drain implements [effect.Drainer].
func (g *gainChannel) Drain(out []int32) (int, error) {
	if !g.ready {
		g.calculate()
		g.ready = true
	}
	n, err := g.samples.Read(out, g.position)
	if err != nil {
		return 0, err
	}
	if n == 0 {
		return 0, io.EOF
	}
	g.position += int64(n)
	g.apply(out[:n], out[:n], g.factor)
	return n, nil
}

// Stop implements [effect.Stopper].
func (g *gainChannel) Stop() error { return g.samples.Close() }
