// Tests for one compressor
//
// This file is part of ffmpeg-go.
//
// ffmpeg-go is free software; you can redistribute it and/or modify
// it under the terms of the GNU General Public License version 2
// as published by the Free Software Foundation.
//
// ffmpeg-go is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU General Public License for more details.

package typea

import (
	"fmt"
	"math"
	"testing"

	"github.com/avsuite-go/ffmpeg/sox/dolby/internal/compander"
)

// TestLimiter does the test of a compressor in the manual of the Dolby 361, page 12.5, with the voltages of page 12.8.
func TestLimiter(t *testing.T) {
	const rate = 48000.
	for _, speed := range []float64{1, 2} {
		for _, test := range []struct {
			in, low, high float64 // The voltages at the input and at the output, in mV.
			control       float64 // The increase of the voltage at C106 in V.
		}{{2, 16, 18, 0}, {10, 55, 63, .4}, {40, 67, 77, .6}} {
			t.Run(fmt.Sprint(speed, test.in), func(t *testing.T) {
				l := newLimiter(compander.Remainder{}, amplifier, 1, speed, rate)
				sum, control := 0., 0.
				for i := range int(rate) {
					out := l.Next(test.in / 1000 * math.Sqrt2 * math.Sin(2*math.Pi*850*float64(i)/rate))
					if i >= rate/2 {
						sum += float64(out*out) / (rate / 2)
						control += l.second / (rate / 2)
					}
				}
				if out := 1000 * math.Sqrt(sum); out < test.low || out > test.high {
					t.Errorf("the output is %.1f mV, want %g mV to %g mV", out, test.low, test.high)
				}
				if math.Abs(control-test.control) > .05 { // The manual has one decimal place.
					t.Errorf("the control voltage is %.2f V, want %g V", control, test.control)
				}
			})
		}
	}
}
