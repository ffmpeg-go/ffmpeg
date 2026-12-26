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

	_ "github.com/avsuite-go/ffmpeg/sox/effect/level" // For the effect "gain".
	"github.com/avsuite-go/ffmpeg/sox/internal/soxtest"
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
		{Effects: "sinc 3k"},
		{Effects: "sinc -4k"},
		{Effects: "sinc 1k-4k", Channels: 1},
		{Effects: "sinc -r 4k-1k"},
		{Effects: "sinc -a 60 -t 200 300-5k -t 1k"},
		{Effects: "sinc -n 101 -M 300-5k", Tolerance: 1},
		{Effects: "sinc -b 7 -I 500"},
		{Effects: "sinc -p 80 -n 501 -%12", Tolerance: 1},
		{Effects: "sinc -n 51 -L -C4", Frames: 30},
		{Effects: "sinc -d -23k"},
		{Effects: "fir .1 .2 .4 .3", Channels: 3, Tolerance: 1},
		{Effects: "fir testdata/fir.txt", Tolerance: 1},
		{Effects: "firfit 100 -20 1k 0 5k -5 10k -50"},
		{Effects: "firfit testdata/firfit.txt", Rate: 8000},
		{Effects: "hilbert"},
		{Effects: "hilbert -n 17", Channels: 1},
		{Effects: "loudness"},
		{Effects: "loudness 6 70 200", Rate: 96000},
	})
}
