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

package ctext

import (
	"math"
	"strings"
	"testing"
)

// TestPrintf compares the text with the output of printf in the GNU C Library.
func TestPrintf(t *testing.T) {
	var b strings.Builder
	Printf(&b, "%g|%g|%g|%g|%9.2f|%6.1f|%g|%f|%d", 1e6, 100000., 1.5e-5, 0.1234567, math.Inf(-1), math.Inf(1), math.NaN(), 2.5, 7)
	if want := "1e+06|100000|1.5e-05|0.123457|     -inf|   inf|-nan|2.500000|7"; b.String() != want {
		t.Errorf("got  %s\nwant %s", b.String(), want)
	}
}

// TestCompact checks each type of number.
func TestCompact(t *testing.T) {
	for value, want := range map[float64]string{
		0: "0", 1: "1", 2.5: "2.50", 12: "12", 999: "999", 1000: "1.00k", 44100: "44.1k", 123456: "123k", 2646000: "2.65M", 1e30: "1.00e+30",
	} {
		if got := Compact(value); got != want {
			t.Errorf("%g: got %s, want %s", value, got, want)
		}
	}
}
