// tests for the curves
//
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

package gaincurve

import (
	"math"
	"testing"
)

// TestCurve compares the values between the points with the correct values.
func TestCurve(t *testing.T) {
	c := Curve[float64]{Positions: []float64{0, 1, 3, 4}, Values: []float64{2, 4, 8, 10}}
	for _, test := range []struct {
		x     float64
		index int
	}{{0, 0}, {0.25, 0}, {1, 0}, {1, 1}, {2.5, 1}, {4, 2}} {
		want := 2 + 2*test.x
		if got := c.Line(test.x, test.index); math.Abs(got-want) > 1e-12 {
			t.Errorf("Line(%g) = %g, not %g", test.x, got, want)
		}
		// The cubic curve is a line only between the segments at its ends, where the slope becomes zero.
		if got := c.Cubic(test.x, test.index); test.x != 0.25 && math.Abs(got-want) > 1e-12 {
			t.Errorf("Cubic(%g) = %g, not %g", test.x, got, want)
		}
	}
	c.Values = []float64{0, 0, 6, 6}
	if got := c.Cubic(2, 1); got != 3 {
		t.Errorf("the center of a step is %g, not 3", got)
	}
	if got := c.Cubic(0.5, 0); got != 0 {
		t.Errorf("the value before a step is %g, not 0", got)
	}
}
