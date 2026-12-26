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

package modulation

import (
	"testing"

	"github.com/avsuite-go/ffmpeg/sox/internal/soxtest"
)

// TestReference compares the effects with the C version.
func TestReference(t *testing.T) {
	soxtest.Compare(t, []soxtest.Case{
		// These three are from the test chorus-glitch of sox_ng.
		{Effects: "chorus 1.0 0.4 7.99999 1.0 83.3333 4 -t"},
		{Effects: "chorus -l 1.0 0.4 7.99999 1.0 83.3333 4 -t"},
		{Effects: "chorus -q 1.0 0.4 7.99999 1.0 83.3333 4 -t"},
		{Effects: "chorus"},
		{Effects: "chorus -l 0.7 0.9 55 0.4 0.25 2 -t"},
		{Effects: "chorus -q -t 0.5 0.9 50 0.4 0.25 2 -t 60 0.32 0.4 2.3 -t 40 0.3 0.3 1.3 -s", Channels: 3},
		{Effects: "chorus -n .5 1 1 -.9 100 .5"},
		{Effects: "chorus .5 1 0 .9 100 .5", Channels: 1},
		{Effects: "phaser"},
		{Effects: "phaser 0.89 0.85 1 0.24 2 -t"},
		{Effects: "phaser -l -t 0.6 0.66 3 0.6 2"},
		{Effects: "phaser -q .5 1 7 -.7 13", Channels: 1},
		{Effects: "flanger"},
		{Effects: "flanger -n 5 3 50 80 2 t 40"},
		{Effects: "flanger 0 2 0 71 0.5 sine 25 quadratic", Channels: 5},
		{Effects: "flanger -q 30 10 -90 100 10 tri 100 lin"},
		{Effects: "flanger 1 1 0 inf"},
		{Effects: "synth"},
		{Effects: "synth .5 sine 300-3300", Tolerance: 1},
		{Effects: "synth .7 sine 300/3300 square mix 400:100", Tolerance: 1},
		{Effects: "synth .7 square 2000+20 0 0 20 sawtooth amod 10"},
		{Effects: "synth triangle fmod 3 10 30 20 trapezium 200 trapezium 200 -20 0 20 trapezium 100 0 0 70 trap 90 0 0 20 40", Channels: 5},
		{Effects: "synth exp 200 exp mix 300 0 50 30 90", Tolerance: 1},
		{Effects: "synth whitenoise tpdf pink mix brown noise fmod", Channels: 5},
		{Effects: "synth pluck C3 pluck mix E4 0 1 60 100 pluck %3 0 0 20 30", Channels: 3, Tolerance: 1},
		{Effects: "synth sine vdelay 5,3,40 2 triangle vdelay 10 3"},
		{Effects: "synth -j C -n .4 sine D4 sine %5.5", Tolerance: 1},
		{Effects: "synth -p 3 .4 25 sine F#4 sine B5", Tolerance: 1},
		{Effects: "tremolo 5"},
		{Effects: "tremolo .3 93.7", Channels: 1},
	})
}
