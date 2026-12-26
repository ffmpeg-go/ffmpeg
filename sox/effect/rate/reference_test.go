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

package rate

import (
	"testing"

	_ "github.com/avsuite-go/ffmpeg/sox/effect/edit"
	"github.com/avsuite-go/ffmpeg/sox/internal/soxtest"
)

// TestReference compares the effects with the C version.
//
// If the rates have only a small common divisor, the last samples of the C version are not correct, and their number is
// too large. The tests of these rates remove the end. The filters with a phase that is not linear depend on the accuracy
// of the logarithm and the exponential function.
func TestReference(t *testing.T) {
	soxtest.Compare(t, []soxtest.Case{
		{Effects: "rate 48k"},
		{Effects: "rate 22050"},
		{Effects: "rate 88200"},
		{Effects: "rate 8k", Rate: 192000},
		{Effects: "rate 192k", Rate: 8000, Channels: 1},
		{Effects: "rate 16k", Channels: 3},
		{Effects: "rate 11025", Channels: 1},
		{Effects: "rate 44100", Rate: 48000},
		{Effects: "rate 32k", Rate: 48000},
		{Effects: "rate 44.1k", Rate: 14700},
		{Effects: "rate 44101 , trim 0 .9"},
		{Effects: "rate 4410", Rate: 96000},
		{Effects: "rate -q 48k"},
		{Effects: "rate -q 8k"},
		{Effects: "rate -l 48k"},
		{Effects: "rate -l 12345.6"},
		{Effects: "rate -l 32k", Rate: 48000},
		{Effects: "rate -m 48k"},
		{Effects: "rate -m 8k"},
		{Effects: "rate -g 48001 , trim 0 .9"},
		{Effects: "rate -h -s 48k"},
		{Effects: "rate -e -i 1 37k"},
		{Effects: "rate -v 48k"},
		{Effects: "rate -v 33333"},
		{Effects: "rate -u 50001"},
		{Effects: "rate -u -b 90 -a 32k"},
		{Effects: "rate -M 48k", Tolerance: 32},
		{Effects: "rate -I 32k", Tolerance: 1},
		{Effects: "rate -p 70 22050", Tolerance: 1},
		{Effects: "rate -m -M 24k", Tolerance: 2},
		{Effects: "rate -d 18 -B 85 40k"},
		{Effects: "rate -R 140 -A 90 -b 95 40k"},
		{Effects: "rate -n 22050"},
		{Effects: "rate -n -f 88200"},
		{Effects: "rate -t 48001 , trim 0 .9", Tolerance: 1},
		{Effects: "rate -c 100 47999 , trim 0 .9"},
		{Effects: "rate -i 2 48k"},
		{Effects: "rate 48k", Frames: 1000},
		{Effects: "rate 88200", Frames: 100},
		{Effects: "rate 48k", Frames: 1},
	})
}
