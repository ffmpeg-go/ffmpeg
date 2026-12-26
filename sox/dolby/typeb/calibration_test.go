// Tests for the calibration of the effect dolbyb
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

package typeb

import (
	"fmt"
	"testing"
)

// TestKnown does the calibration again for the levels in the table.
func TestKnown(t *testing.T) {
	for s, want := range known {
		t.Run(fmt.Sprint(s), func(t *testing.T) {
			t.Parallel()
			if got := calibrate(newCircuit(s.form, s.rate, s.factor, s.all), s.rate); got != want {
				t.Errorf("got %v, want %v", got, want)
			}
		})
	}
}
