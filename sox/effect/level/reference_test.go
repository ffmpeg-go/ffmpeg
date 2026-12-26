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

package level

import (
	"testing"

	"github.com/avsuite-go/ffmpeg/sox/internal/soxtest"
)

// TestReference compares the effects with the C version.
func TestReference(t *testing.T) {
	const compand = `compand .3,1 6:-70,-60,-20 -5 -90 `
	soxtest.Compare(t, []soxtest.Case{
		{Effects: "vol .5"},
		{Effects: "vol 1.7"},
		{Effects: "vol -1"},
		{Effects: "vol 6dB"},
		{Effects: "vol 4 power"},
		{Effects: "vol 2 amplitude .05"},
		{Effects: "dcshift .1"},
		{Effects: "dcshift -.6 .02"},
		{Effects: "dcshift .4 .05"},
		{Effects: "gain -3"},
		{Effects: "gain 5"},
		{Effects: "gain -n"},
		{Effects: "gain -n -3"},
		{Effects: "gain -e"},
		{Effects: "gain -en -1"},
		{Effects: "gain -B"},
		{Effects: "gain -b 2"},
		{Effects: "gain -bn"},
		{Effects: "gain -l 6"},
		{Effects: "gain -h -6 , contrast , gain -r"},
		{Effects: "norm"},
		{Effects: "norm -3", Channels: 1},
		{Effects: "contrast"},
		{Effects: "contrast 0"},
		{Effects: "contrast 100"},
		{Effects: "softvol 1 0 .1", Half: true},
		{Effects: "softvol 3 0 1", Half: true},
		{Effects: "softvol 8 .5 3", Half: true},
		{Effects: "saturation", Tolerance: 512},
		{Effects: "saturation tanh .5 .2 3", Tolerance: 512},
		{Effects: "saturation sqrt"},
		{Effects: "saturation s .7 .1 .2"},
		{Effects: "saturation diode 1 .1 .3"},
		{Effects: "overdrive"},
		{Effects: "overdrive 5 60"},
		{Effects: "overdrive 0"},
		{Effects: compand + "0", Tolerance: 1},
		{Effects: compand + "0.2", Tolerance: 1},
		{Effects: compand + "0.2", Channels: 1, Half: true, Tolerance: 1},
		{Effects: "compand .3,1 6:-70,-60,-20 -30 -90 2", Frames: 5000, Half: true},
		{Effects: "compand .1,.2,.05,.3 -inf,-50.1,-inf,-50,-50"},
		{Effects: "compand 0,0 -40,-10,-20,-5"},
		{Effects: "compand 0.02,0.20 5:-60,-40,-10 -5 -90 0.1", Channels: 3},
		{Effects: "compand .1,.2 -60,-60,-30,-30,-10,-20,0,-15 3"},
		{Effects: `mcompand "0.005,0.1 -47,-40,-34,-34,-17,-33" 100 "0.003,0.05 -47,-40,-34,-34,-17,-33" 400 ` +
			`"0.000625,0.0125 -47,-40,-34,-34,-15,-33" 1600 "0.0001,0.025 -47,-40,-34,-34,-31,-31,-0,-30" 6400 ` +
			`"0,0.025 -38,-31,-28,-28,-0,-25"`, Half: true},
		{Effects: `mcompand "0.1,0.2 -40,-20"`, Channels: 1},
	})
}
