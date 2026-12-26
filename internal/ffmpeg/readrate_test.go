// Tests of the speed limit
// Copyright (c) 2026 The ffmpeg-go authors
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

package ffmpeg

import (
	"testing"
	"time"
)

// TestReadRate checks the delay before a packet, also after a delay in the program.
func TestReadRate(t *testing.T) {
	start := time.Now()
	r := readRate{rate: 2, burst: 500_000, catchUp: 4, start: start}
	for _, test := range []struct {
		progress int64         // It is in microseconds.
		now      time.Duration // The time after the start.
		want     time.Duration
	}{
		{400_000, 0, 0},
		{700_000, 0, 200 * time.Millisecond},
		{2_500_000, time.Second, 0},
		// After 3 seconds, the program can be at 6.5 seconds. The packet at 3.5 seconds is too late.
		{3_500_000, 3 * time.Second, 0},
		{4_600_000, 3250 * time.Millisecond, 100 * time.Millisecond},
		// The program is at the usual rate again.
		{9_000_000, 4 * time.Second, 500 * time.Millisecond},
	} {
		if got := r.delay(test.progress, start.Add(test.now)); got != test.want {
			t.Errorf("packet at %d us after %v: got %v, want %v", test.progress, test.now, got, test.want)
		}
	}
}
