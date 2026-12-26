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

package celp

import (
	"math"
	"testing"
)

// signal returns a signal for the tests.
//
// Parameters:
//   - n: the number of samples.
func signal(n int) []float32 {
	s := make([]float32, n)
	for i := range s {
		s[i] = float32(math.Sin(float64(i*i%97))) + float32(i%7)*0.01
	}
	return s
}

// TestCorrelate compares the results with those of Dot.
func TestCorrelate(t *testing.T) {
	data, block := signal(80), signal(29)
	for count := 1; count < 14; count++ {
		got := make([]float32, count)
		Correlate(got, block, data)
		for i, v := range got {
			if want := Dot(block, data[count-1-i:]); v != want {
				t.Errorf("distance %d of %d: got %v, want %v", i, count, v, want)
			}
		}
	}
}

// TestSynthesize compares the results with those of the simple formula, and applies the opposite filter.
func TestSynthesize(t *testing.T) {
	lpc := []float32{-0.9, 0.4, -0.2, 0.1, 0.05, -0.03}
	in, order := signal(43), len(lpc)
	out, simple := make([]float32, order+len(in)), make([]float64, order+len(in))
	for i, v := range signal(order) {
		out[i], simple[i] = v, float64(v)
	}
	Synthesize(out, in, lpc)
	for n, v := range in {
		sum := float64(v)
		for i, f := range lpc {
			sum -= float64(f) * simple[order+n-1-i]
		}
		if simple[order+n] = sum; math.Abs(sum-float64(out[order+n])) > 1e-5 {
			t.Errorf("sample %d: got %v, want %v", n, out[order+n], sum)
		}
	}
	white := make([]float32, len(in))
	Whiten(white, out, lpc)
	for i, v := range white {
		if math.Abs(float64(v-in[i])) > 1e-5 {
			t.Errorf("sample %d after the opposite filter: got %v, want %v", i, v, in[i])
		}
	}
}

// TestSynthesizeInt16 examines the behavior of the filter if a result is too large.
func TestSynthesizeInt16(t *testing.T) {
	in, lpc := []int16{30000, 0, 0}, []int16{-8192, 0} // Each result is two times the result before it.
	out := make([]int16, len(lpc)+len(in))
	if !SynthesizeInt16(out, in, lpc, Rounding{}) || out[3] != math.MaxInt16 {
		t.Errorf("got %v, want the largest number", out)
	}
	if SynthesizeInt16(out, in, lpc, Rounding{Strict: true}) {
		t.Error("the strict filter did not stop")
	}
}

// TestClip examines the limits and a number that is not valid.
func TestClip(t *testing.T) {
	for _, c := range [][2]float32{{-3, -1}, {0.5, 0.5}, {3, 1}, {float32(math.NaN()), 1}} {
		if got := Clip(c[0], -1, 1); got != c[1] {
			t.Errorf("Clip(%v): got %v, want %v", c[0], got, c[1])
		}
	}
}

// BenchmarkFilters measures the slowest functions.
func BenchmarkFilters(b *testing.B) {
	in, lpc := signal(40), make([]float32, 16)
	lpc[0] = -0.5
	out, results := make([]float32, 56), make([]float32, 12)
	b.Run("Synthesize", func(b *testing.B) {
		for b.Loop() {
			Synthesize(out, in, lpc)
		}
	})
	b.Run("Correlate", func(b *testing.B) {
		for b.Loop() {
			Correlate(results, in, out)
		}
	})
	b.Run("Dot", func(b *testing.B) {
		for b.Loop() {
			for i := range results {
				results[i] = Dot(in, out[i:])
			}
		}
	})
}
