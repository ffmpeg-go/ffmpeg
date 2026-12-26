// Tests for the measurement of the loudness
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


package ebur128

import (
	"math"
	"testing"
)

// TestMeter measures the test signals 1 and 3 of EBU Tech 3341. They are sine waves with different volumes.
func TestMeter(t *testing.T) {
	const rate = 48000
	for _, parts := range [][][2]float64{
		{{20, -23}},
		{{10, -36}, {60, -23}, {10, -36}},
	} {
		m := New(2, rate, false)
		for _, part := range parts {
			samples := make([]float64, 2*int(part[0]*rate))
			for i := range samples {
				samples[i] = math.Pow(10, part[1]/20) * math.Sin(2*math.Pi*1000*float64(i/2)/rate)
			}
			m.Add(samples)
		}
		if got := m.Global(); math.Abs(got+23) > 0.1 {
			t.Errorf("%v: the loudness is %.2f LUFS, want -23", parts, got)
		}
		if got := 20 * math.Log10(m.Peak()); math.Abs(got+23) > 0.01 {
			t.Errorf("%v: the peak is %.2f dBFS, want -23", parts, got)
		}
	}
	if m := New(1, rate, true); !math.IsInf(m.Global(), -1) || m.Range() != 0 || m.Threshold() != Silence {
		t.Error("the results for no sound are not correct")
	}
}

// BenchmarkAdd measures the time for one second of stereo sound.
func BenchmarkAdd(b *testing.B) {
	m, samples := New(2, 48000, false), make([]float64, 2*48000)
	for i := range samples {
		samples[i] = float64(i%777)/777 - 0.5
	}
	b.SetBytes(int64(len(samples) * 8))
	for b.Loop() {
		m.Add(samples)
	}
}
