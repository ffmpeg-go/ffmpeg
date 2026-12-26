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

package tempo

import (
	"testing"

	_ "github.com/avsuite-go/ffmpeg/sox/effect/level"
	"github.com/avsuite-go/ffmpeg/sox/internal/soxtest"
)

// TestReference compares the effects with the C version.
func TestReference(t *testing.T) {
	soxtest.Compare(t, []soxtest.Case{
		{Effects: "speed 1.5"},
		{Effects: "speed 1200c"},
		{Effects: "speed 1"},
		{Effects: "stretch 1.4"},
		{Effects: "stretch .7"},
		{Effects: "stretch 2.5 50 sqrt", Channels: 1},
		{Effects: "stretch .6 30 half .9"},
		{Effects: "stretch 3 10 quarter .6 .3"},
		{Effects: "stretch 1.2", Frames: 100},
		{Effects: "tempo 1.3"},
		{Effects: "tempo -q .7", Channels: 1},
		{Effects: "tempo -m 2 , vol .5", Channels: 3},
		{Effects: "tempo -s .8 30 15 10"},
		{Effects: "tempo -l 1.1"},
		{Effects: "tempo -q 5 60"},
		{Effects: "tempo .5", Frames: 100},
		{Effects: "pitch 300"},
		{Effects: "pitch -q -700.5", Rate: 8000},
		{Effects: "bend .1,300,.3 .1,-400,.2"},
		{Effects: "bend -f 40 -o 8 0,1200,=.5", Channels: 1},
		{Effects: "bend .2,-900,-0"},
	})
}
