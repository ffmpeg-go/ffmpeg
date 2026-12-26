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

package edit

import (
	"testing"

	"github.com/ffmpeg-go/ffmpeg/sox/internal/soxtest"
)

// TestReference compares the effects with the C version.
func TestReference(t *testing.T) {
	soxtest.Compare(t, []soxtest.Case{
		{Effects: "trim .2"},
		{Effects: "trim .2 .3"},
		{Effects: "trim 0 1000s 500s 20s"},
		{Effects: "trim =.1 -.2 , trim 0 10000s"},
		{Effects: "trim 5"},
		{Effects: "trim -.3"},
		{Effects: "trim"},
		{Effects: "trim 0"},
		{Effects: "pad .1"},
		{Effects: "pad .1 .2"},
		{Effects: "pad 1s@.1 30000s@.5 7s@-0", Channels: 3},
		{Effects: "pad %1"},
		{Effects: "pad 100s %30000s@-0"},
		{Effects: "fade 0.2"},
		{Effects: "fade q .2 0"},
		{Effects: "fade h .2 .8 .3"},
		{Effects: "fade t .1 -.1"},
		{Effects: "fade l .3 1 .2", Tolerance: 1},
		{Effects: "fade p .5 0 .5", Channels: 1},
		{Effects: "fade s 0 1.5 .7"},
		{Effects: "repeat"},
		{Effects: "repeat 3", Channels: 3},
		{Effects: "repeat 0"},
		{Effects: "reverse"},
		{Effects: "reverse", Channels: 1, Frames: 100000},
		{Effects: "upsample"},
		{Effects: "upsample 7", Channels: 1},
		{Effects: "downsample"},
		{Effects: "downsample 13", Channels: 3},
	})
}
