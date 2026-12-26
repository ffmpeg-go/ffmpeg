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

package dither

import (
	"testing"

	_ "github.com/avsuite-go/ffmpeg/sox/effect/edit"
	"github.com/avsuite-go/ffmpeg/sox/internal/soxtest"
)

// TestReference compares the effects with the C version.
func TestReference(t *testing.T) {
	cases := []soxtest.Case{
		{Effects: "dither -p 16"},
		{Effects: "dither -p 8 -S", Channels: 3},
		{Effects: "dither -a -p 12 , pad 0 1000s , dither -a -p 9"},
		{Effects: "dither -a -s -p 12 , pad 0 1000s , dither -a -f gesemann -p 9"},
		{Effects: "dither -s -p 16", Rate: 96000},
		{Effects: "dither -p 1", Rate: 2822400, Frames: 20000},
		{Effects: "sdm", Rate: 2822400, Frames: 20000},
		{Effects: "sdm -f sdm-7", Rate: 5644800, Frames: 20000},
		{Effects: "sdm -f clans-5 -t 13 -n 16 -l 300", Rate: 2822400, Frames: 10000},
		{Effects: "sdm -t 32 -n 4", Rate: 11289600, Frames: 10000, Channels: 1},
		{Effects: "sdm -t 5 -n 32", Rate: 2822400, Frames: 500},
		{Effects: "sdm , dop", Rate: 2822400, Frames: 20000},
		{Effects: "sdm , dop", Rate: 2822400, Frames: 20001, Channels: 3},
	}
	for _, s := range shapes {
		if n := len(s.coefficients); n >= 6 && n <= 8 && !s.feedback {
			continue // The C version stops with an error for this length.
		}
		cases = append(cases, soxtest.Case{Effects: "dither -p 14 -f " + s.name, Rate: int(s.rate), Frames: 5000})
	}
	soxtest.Compare(t, cases)
}
