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

package channel

import (
	"testing"

	_ "github.com/avsuite-go/ffmpeg/sox/effect/level" // For the effect "gain".
	"github.com/avsuite-go/ffmpeg/sox/internal/soxtest"
)

// TestReference compares the effects with the C version.
func TestReference(t *testing.T) {
	soxtest.Compare(t, []soxtest.Case{
		{Effects: "remix 1,2"},
		{Effects: "remix -"},
		{Effects: "remix 2 1 0 1"},
		{Effects: "remix 1v.3,2v-1.2 2p-3 1i,2i6"},
		{Effects: "remix -m 1,2"},
		{Effects: "remix -a 1v1.5,2"},
		{Effects: "remix -p 1-3 2-,1", Channels: 5},
		{Effects: "remix 3-1v.2,5 1,", Channels: 5},
		{Effects: "oops"},
		{Effects: "swap"},
		{Effects: "swap", Channels: 5},
		{Effects: "swap", Channels: 1},
		{Effects: "channels 1"},
		{Effects: "channels 2", Channels: 5},
		{Effects: "channels 5"},
		{Effects: "earwax"},
		{Effects: "earwax", Frames: 10},
		{Effects: "gain -h , earwax , gain -r"},
		{Effects: "delay .1"},
		{Effects: "delay 0 1000s"},
		{Effects: "delay 0.1 +0.3 -0.2", Channels: 4},
		{Effects: "delay 2 .7", Frames: 10000},
		{Effects: "centercut"},
		{Effects: "centercut -w 256 -a .7", Frames: 2000},
		{Effects: "centercut -b -w 2048", Half: true, Frames: 2700},
		{Effects: "centercut -w 8 -a 2", Frames: 1000},
	})
}
