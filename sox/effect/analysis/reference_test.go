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

package analysis_test

import (
	"testing"

	_ "github.com/avsuite-go/ffmpeg/sox/effect/analysis"
	_ "github.com/avsuite-go/ffmpeg/sox/effect/edit"
	"github.com/avsuite-go/ffmpeg/sox/internal/soxtest"
)

// TestReports compares the text with the C version.
func TestReports(t *testing.T) {
	soxtest.CompareReports(t, 0, []soxtest.Case{
		{Effects: "stats"},
		{Effects: "stats", Channels: 1},
		{Effects: "stats", Channels: 3, Frames: 1000},
		{Effects: "stats -b 16 -w .1"},
		{Effects: "stats -w .36"}, // From the test BUG-293 of sox_ng.
		{Effects: "stats -x 24"},
		{Effects: "stats -s 20", Half: true},
		{Effects: "stats -j"},
		{Effects: "stats -j", Channels: 1, Half: true},
		{Effects: "trim 0 1s , pad 5000s , trim 0 5000s , stats"},
		{Effects: "stat"},
		{Effects: "stat -s 1000 -rms", Channels: 1},
		{Effects: "stat -v"},
		{Effects: "stat -j -rms"},
		{Effects: "stat -a -j", Channels: 3, Frames: 700},
		{Effects: "stat -freq", Channels: 1, Frames: 10000},
		{Effects: "stat -d", Frames: 1000},
		{Effects: "stat", Channels: 1, Frames: 1},
		{Effects: "trim 0 1s , pad 5000s , trim 0 5000s , stat -rms"},
	})
}

// TestReference checks that the effects do not change the sound.
func TestReference(t *testing.T) {
	soxtest.Compare(t, []soxtest.Case{{Effects: "stat"}, {Effects: "stats"}, {Effects: "stat -freq"}})
}
