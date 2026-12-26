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

package echo

import (
	"testing"

	"github.com/avsuite-go/ffmpeg/sox/internal/soxtest"
)

// TestReference compares the effects with the C version.
func TestReference(t *testing.T) {
	soxtest.Compare(t, []soxtest.Case{
		{Effects: "echo 0.8 0.88 60 0.4"},
		{Effects: "echo 0.8 0.9 1000 0.3 1800 0.25"},
		{Effects: "echo 0.8 0.9 0 0.3 50 0.25", Channels: 1},
		{Effects: "echo 0.8 0.9 0 0.3"},
		{Effects: "echo 1 1 6 .9 .5 -2"},
		{Effects: "echos 0.8 0.7 700 0.25 700 0.3"},
		{Effects: "echos 0.8 0.7 .1 0.25 9 0.3 3 .9", Channels: 3},
		{Effects: "reverb"},
		{Effects: "reverb", Channels: 1},
		{Effects: "reverb -w 80 20 60 70 30 4"},
		{Effects: "reverb 20 90 30 0 100 -3"},
		{Effects: "reverb 60", Channels: 3, Rate: 8000},
	})
}
