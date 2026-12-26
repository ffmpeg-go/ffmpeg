// tests for the window functions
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

package window

import (
	"math"
	"slices"
	"testing"
)

// TestNew examines the shape of each function. The filter hilbert compares the values with those of FFmpeg.
func TestNew(t *testing.T) {
	for name, f := range Names {
		const size = 201
		values := New(Function(f), size)
		if middle := values[size/2]; middle < 0.99 || middle != slices.Max(values) {
			t.Errorf("%s: the value in the middle is %v", name, middle)
		}
		for i, v := range values {
			if other := values[size-1-i]; math.Abs(float64(v-other)) > 1e-6 {
				t.Errorf("%s: the values %v and %v at %d are not symmetric", name, v, other, i)
				break
			}
		}
	}
}
