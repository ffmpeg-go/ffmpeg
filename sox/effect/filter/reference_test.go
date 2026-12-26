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

package filter

import (
	"testing"

	_ "github.com/ffmpeg-go/ffmpeg/sox/effect/level" // For the effect "gain".
	"github.com/ffmpeg-go/ffmpeg/sox/internal/soxtest"
)

// TestReference compares the filters with the C version.
func TestReference(t *testing.T) {
	soxtest.Compare(t, []soxtest.Case{
		{Effects: "highpass 300"},
		{Effects: "highpass -1 300"},
		{Effects: "highpass 1k 2q", Channels: 1},
		{Effects: "lowpass 3k"},
		{Effects: "lowpass -1 3k"},
		{Effects: "lowpass 500 1.5o", Rate: 8000},
		{Effects: "bandpass 1000 200"},
		{Effects: "bandpass -c 1000 200h"},
		{Effects: "bandreject 1000 1q"},
		{Effects: "allpass 700 0.5q"},
		{Effects: "allpass -1 700"},
		{Effects: "allpass -2 700"},
		{Effects: "bass +6"},
		{Effects: "bass -10 200 0.8s"},
		{Effects: "treble 5"},
		{Effects: "treble -6 5k 1s"},
		{Effects: "equalizer 1000 1q 6"},
		{Effects: "equalizer 440 2o -12"},
		{Effects: "band 800"},
		{Effects: "band 800 100"},
		{Effects: "band -n 800 1q"},
		{Effects: "deemph"},
		{Effects: "deemph", Rate: 48000},
		{Effects: "riaa"},
		{Effects: "riaa", Rate: 96000, Tolerance: 1},
		{Effects: "biquad .2 .3 .1 1 -.4 .2"},
		{Effects: "gain -h , bass 9 , gain -r"},
		{Effects: "lowpass 1k", Frames: 3},
	})
}
