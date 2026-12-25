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

package audiodsp

import (
	"math"
	"math/rand/v2"
	"slices"
	"testing"
)

// noise makes random samples.
//
// Parameters:
//   - n: the number of samples.
func noise(n int) []float32 {
	r := rand.New(rand.NewPCG(1, uint64(n)))
	samples := make([]float32, n)
	for i := range samples {
		samples[i] = r.Float32()*2 - 1
	}
	return samples
}

// TestKernels compares the vector versions with the plain versions for different lengths.
func TestKernels(t *testing.T) {
	for _, n := range []int{4, 8, 60, 64, 128, 480} {
		last, next, window := noise(n), noise(n + 1)[1:], noise(2*n)
		want := make([]float32, 2*n)
		overlap(want, last, next, window)
		for name, f := range Overlap.All() {
			got := make([]float32, 2*n)
			f(got, last, next, window)
			if !slices.Equal(got, want) {
				t.Errorf("%s: the overlap of %d samples is different", name, n)
			}
		}
		half := window[:n]
		applyWindow(want, last, next, half)
		for name, f := range Window.All() {
			got := make([]float32, 2*n)
			f(got, last, next, half)
			if !slices.Equal(got, want) {
				t.Errorf("%s: the window of %d samples is different", name, n)
			}
		}
		scale(want, window, 0.3)
		for name, f := range Scale.All() {
			got := make([]float32, 2*n)
			f(got, window, 0.3)
			if !slices.Equal(got, want) {
				t.Errorf("%s: the scale of %d samples is different", name, n)
			}
		}
		clear(want)
		copy(want, last)
		mulAdd(want, window, 0.3)
		for name, f := range MulAdd.All() {
			got := make([]float32, 2*n)
			copy(got, last)
			f(got, window, 0.3)
			if !slices.Equal(got, want) {
				t.Errorf("%s: the sum of %d samples is different", name, n)
			}
		}
	}
}

// TestWindow makes sure that a window and an overlap keep the energy of a signal, and that the integers agree with the
// floating-point numbers.
func TestWindow(t *testing.T) {
	const n = 256
	var window [n]float32
	var fixed [n]int32
	KBDWindow(window[:], 5)
	KBDWindow(fixed[:], 5)
	for i, w := range window {
		opposite := float64(window[n-1-i])
		if sum := float64(w)*float64(w) + opposite*opposite; math.Abs(sum-1) > 1e-6 {
			t.Fatalf("the sum of the squares at %d is %g", i, sum)
		}
		if math.Abs(float64(fixed[i])/(1<<31)-float64(w)) > 1e-6 {
			t.Fatalf("the integer at %d is %d, but the number is %g", i, fixed[i], w)
		}
	}
	last, next := noise(n/2), noise(n/2 + 1)[1:]
	var integers [2][n / 2]int32
	for i := range last {
		integers[0][i], integers[1][i] = int32(last[i]*(1<<22)), int32(next[i]*(1<<22))
	}
	var want [n]float32
	var got [n]int16
	overlap(want[:], last, next, window[:])
	OverlapInt16(got[:], integers[0][:], integers[1][:], fixed[:], 8)
	for i := range got {
		if math.Abs(float64(got[i])-float64(want[i])*(1<<14)) > 1 {
			t.Fatalf("the integer sample %d is %d, not %g", i, got[i], want[i]*(1<<14))
		}
	}
}

// BenchmarkKernels measures all versions.
func BenchmarkKernels(b *testing.B) {
	last, next, window, dst := noise(128), noise(129)[1:], noise(256), make([]float32, 256)
	for name, f := range Overlap.All() {
		b.Run("overlap/"+name, func(b *testing.B) {
			for b.Loop() {
				f(dst, last, next, window)
			}
		})
	}
	for name, f := range MulAdd.All() {
		b.Run("mulAdd/"+name, func(b *testing.B) {
			for b.Loop() {
				f(dst, window, 1e-9)
			}
		})
	}
}
