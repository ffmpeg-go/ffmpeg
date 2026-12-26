// libSoX Compander Crossover Filter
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

// Ported to Go from src/mcompand_xover.h in sox_ng 14.9.0.1.

package level

import (
	"math"

	"github.com/avsuite-go/ffmpeg/internal/libm"
	"github.com/avsuite-go/ffmpeg/sox/effect"
)

// crossoverOrder is the order of the Linkwitz-Riley filters. The sum of their outputs has the level of the input at all
// frequencies.
const crossoverOrder = 4

// crossover divides a sound into the parts below and above a frequency.
type crossover struct {
	low, high [crossoverOrder + 1]float64 // The coefficients for the inputs.
	feedback  [crossoverOrder + 1]float64 // The coefficients for the outputs, which are the same for the two parts.
	history   [][crossoverOrder]crossoverFrame
	next      int // The oldest position in the history of each channel.
}

// crossoverFrame has the input and the outputs of the filters for one sample.
type crossoverFrame struct{ in, low, high float64 }

// newCrossover makes the filters.
//
// Parameters:
//   - frequency: the frequency in hertz.
//   - signal: the input.
func newCrossover(frequency float64, signal *effect.Signal) *crossover {
	w := 2 * math.Pi * frequency / signal.Rate
	alpha, cos := libm.Sin(w)/(2*math.Sqrt(.5)), libm.Cos(w)
	norm := 1 + alpha
	low, high := (1-cos)/2/norm, (1+cos)/2/norm
	return &crossover{
		low:      square(low, (1-cos)/norm, low),
		high:     square(high, -(1+cos)/norm, high),
		feedback: square(1, -2*cos/norm, (1-alpha)/norm),
		history:  make([][crossoverOrder]crossoverFrame, signal.Channels),
	}
}

// square returns the square of the polynomial a + bx + cx².
//
// Parameters:
//   - a, b, c: the coefficients.
func square(a, b, c float64) [crossoverOrder + 1]float64 {
	return [...]float64{a * a, 2 * a * b, float64(2*a*c) + float64(b*b), 2 * b * c, c * c}
}

// flow divides samples.
//
// Parameters:
//   - samples: the input. The part above the frequency replaces it.
//   - lows: gets the part below the frequency.
//   - clips: counts the samples that are too large.
func (x *crossover) flow(samples, lows []int32, clips *int64) {
	channels := len(x.history)
	for start := 0; start < len(samples); start += channels {
		for c := range channels {
			history := &x.history[c]
			in := float64(samples[start+c])
			low, high := x.low[0]*in, x.high[0]*in
			for i := 1; i <= crossoverOrder; i++ {
				old := &history[(x.next-i)&(crossoverOrder-1)]
				low += float64(x.low[i]*old.in) - float64(x.feedback[i]*old.low)
				high += float64(x.high[i]*old.in) - float64(x.feedback[i]*old.high)
			}
			history[x.next] = crossoverFrame{in, low, high}
			lows[start+c] = effect.Round(low, clips)
			samples[start+c] = effect.Round(high, clips)
		}
		x.next = (x.next + 1) & (crossoverOrder - 1)
	}
}
