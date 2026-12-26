// This file is part of ffmpeg-go.
//
// libSoX earwax - makes listening to headphones easier     November 9, 2000
//
// Copyright (c) 2000 Edward Beingessner And Sundry Contributors.
//
// This source code is freely redistributable and may be used for
// any purpose.  This copyright notice must be maintained.
// Edward Beingessner And Sundry Contributors are not responsible for
// the consequences of using this software.

// Ported to Go from src/earwax.c in sox_ng 14.9.0.1.

package channel

import (
	"errors"

	"github.com/avsuite-go/ffmpeg/sox/effect"
)

func init() {
	effect.Register(&effect.Descriptor{Name: "earwax", New: effect.NoArguments(func() effect.Effect { return &earwax{} })})
}

// earwaxTaps is a stereo filter with 32 taps. The first value of each pair is for a sound that comes from 30 degrees
// from the ear, and the second value is for 330 degrees.
var earwaxTaps = [...]int64{
	4, -6, 4, -11, -1, -5, 3, 3, -2, 5, -5, 0, 9, 1, 6, 3,
	-4, -1, -5, -3, -2, -5, -7, 1, 6, -7, 30, -29, 12, -3, -11, 4,
	-3, 7, -20, 23, 2, 0, 1, -6, -14, -5, 15, -18, 6, 7, 15, -10,
	-14, 22, -7, -2, -4, 9, 6, -12, 6, -6, 0, -11, 0, -5, 4, 0,
}

// earwax is the effect "earwax". For a listener with headphones, it moves the sound from inside the head to the front.
type earwax struct {
	context *effect.Context
	history [len(earwaxTaps) - 1]int32 // The last samples of the two channels, divided by 64. The oldest is the first.
	window  []int32
}

// Start implements [effect.Effect].
func (e *earwax) Start(c *effect.Context) ([]effect.Processor, error) {
	if c.In.Rate != 44100 || c.In.Channels != 2 {
		return nil, errors.New("the input must have 2 channels and a rate of 44100 Hz")
	}
	e.context = c
	c.ReduceHeadroom(1 / effect.FromDecibels(-4.4))
	return effect.Together(e), nil
}

// Flow implements [effect.Processor].
func (e *earwax) Flow(in, out []int32) (int, int, error) {
	n := min(len(in), len(out))
	e.window = append(e.window[:0], e.history[:]...)
	for _, v := range in[:n] {
		e.window = append(e.window, v/64)
	}
	for i := range out[:n] {
		// The sum has less than 53 bits. Thus integers and floating-point numbers give the same result.
		var sum int64
		for j, v := range e.window[i:][:len(earwaxTaps)] {
			sum += int64(v) * earwaxTaps[len(earwaxTaps)-1-j]
		}
		out[i] = effect.Round(float64(sum), &e.context.Clips)
	}
	copy(e.history[:], e.window[n:])
	return n, n, nil
}
