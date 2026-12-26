// This file is part of ffmpeg-go.
//
// Multiband compander effect for SoX
// by Daniel Pouzzner <douzzer@mega.nu> 2002-Oct-8
//
// Compander code adapted from the SoX compand effect, by Nick Bailey
//
// SoX is Copyright 1999 Chris Bagwell And Nick Bailey
//
// This source code is freely redistributable and may be used for
// any purpose.  This copyright notice must be maintained.
// Chris Bagwell And Nick Bailey are not responsible for
// the consequences of using this software.

// Ported to Go from src/mcompand.c in sox_ng 14.9.0.1. The filter is in crossover.go.

package level

import (
	"errors"
	"fmt"
	"strings"

	"github.com/avsuite-go/ffmpeg/sox/effect"
)

func init() {
	effect.Register(&effect.Descriptor{Name: "mcompand", Usage: "quoted_compand_args {crossover_frequency quoted_compand_args}",
		Gain: true, New: newMultibandCompand})
}

// multibandCompand is the effect "mcompand". It divides the sound into bands, and each band has its own compressor.
type multibandCompand struct {
	context *effect.Context
	bands   []band
	rest    []int32 // The part of the sound that is above the bands before this one.
	low     []int32 // The part of the sound in this band.
}

// band is a range of frequencies.
type band struct {
	*compressor
	top   float64 // The frequency at the end of the band. Zero if there is no end.
	split *crossover
}

// newMultibandCompand makes the effect "mcompand".
func newMultibandCompand(args []string) (effect.Effect, error) {
	if len(args)%2 == 0 {
		return nil, effect.ErrUsage
	}
	m := &multibandCompand{}
	var previous float64
	for i := 0; i < len(args); i += 2 {
		c, err := newCompressor(strings.Fields(args[i]), effect.MaxSample)
		if err != nil {
			return nil, fmt.Errorf("band %d: %w", i/2+1, err)
		}
		if c.delay > 0 {
			return nil, errors.New("SoX does not support a delay for this effect")
		}
		b := band{compressor: c}
		if i+1 < len(args) {
			top, rest, err := effect.ParseFrequency(args[i+1])
			if err != nil || rest != "" || top <= 0 {
				return nil, fmt.Errorf("the frequency %q is not correct", args[i+1])
			}
			if top < previous {
				return nil, errors.New("each frequency must not be less than the one before it")
			}
			b.top, previous = top, top
		}
		m.bands = append(m.bands, b)
	}
	return m, nil
}

// Start implements [effect.Effect].
func (m *multibandCompand) Start(c *effect.Context) ([]effect.Processor, error) {
	m.context = c
	for i := range m.bands {
		b := &m.bands[i]
		if err := b.start(&c.In); err != nil {
			return nil, err
		}
		if b.top > 0 {
			if b.top > c.In.Rate/2 {
				return nil, errors.New("a frequency must not be more than half of the sample rate")
			}
			b.split = newCrossover(b.top, &c.In)
		}
	}
	return effect.Together(m), nil
}

// Flow implements [effect.Processor].
func (m *multibandCompand) Flow(in, out []int32) (int, int, error) {
	channels, clips := m.context.In.Channels, &m.context.Clips
	n := min(len(in), len(out)) / channels * channels
	if len(m.low) < n {
		m.low = make([]int32, n)
	}
	m.rest = append(m.rest[:0], in[:n]...)
	clear(out[:n])
	low := m.low[:n]
	for i := range m.bands {
		b := &m.bands[i]
		if b.split != nil {
			b.split.flow(m.rest, low, clips)
		} else {
			low = m.rest
		}
		for start := 0; start < n; start += channels {
			frame := low[start:][:channels]
			b.measure(frame)
			b.apply(frame, frame, clips)
		}
		for i, v := range low {
			out[i] = effect.Truncate(float64(out[i])+float64(v), clips)
		}
	}
	return n, n, nil
}
