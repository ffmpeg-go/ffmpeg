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

package mpegaudio

import (
	"math/rand/v2"
	"testing"
)

// noise fills the memory of a synthesis filter with random numbers.
//
// Parameters:
//   - next: a function that returns a random number.
func noise[T number](next func(*rand.Rand) T) *[bands + 512]T {
	r := rand.New(rand.NewPCG(1, 2))
	buffer := new([bands + 512]T)
	for i := range buffer {
		buffer[i] = next(r)
	}
	return buffer
}

// TestWindow compares all versions of the windows of the synthesis filter.
func TestWindow(t *testing.T) {
	floats := noise(func(r *rand.Rand) float32 { return r.Float32()*2 - 1 })
	var want [bands]float32
	floatWindowPlain(&want, floats)
	for name, f := range floatWindow.All() {
		var got [bands]float32
		if f(&got, floats); got != want {
			t.Errorf("%s: %v, not %v", name, got, want)
		}
	}
	integers := noise(func(r *rand.Rand) int32 { return int32(r.Uint32()) })
	var first, second [16]int64
	fixedSumsPlain(&first, &second, integers)
	for name, f := range fixedSums.All() {
		var a, b [16]int64
		if f(&a, &b, integers); a != first || [15]int64(b[1:]) != [15]int64(second[1:]) {
			t.Errorf("%s: %v %v, not %v %v", name, a, b, first, second)
		}
	}
}

// TestAnalysisSums compares all versions of the window of the encoder. The samples include the limits of the numbers.
func TestAnalysisSums(t *testing.T) {
	r := rand.New(rand.NewPCG(3, 4))
	var block [512]int16
	for i := range block {
		block[i] = []int16{-32768, 32767, int16(r.Uint32())}[r.IntN(3)]
	}
	var want [64]int32
	analysisSumsPlain(&want, &block)
	for name, f := range analysisSums.All() {
		var got [64]int32
		if f(&got, &block); got != want {
			t.Errorf("%s: %v, not %v", name, got, want)
		}
	}
}

// BenchmarkWindow measures all versions of the windows of the filters.
func BenchmarkWindow(b *testing.B) {
	for name, f := range floatWindow.All() {
		b.Run("float/"+name, func(b *testing.B) {
			var dst [bands]float32
			buffer := new([bands + 512]float32)
			for b.Loop() {
				f(&dst, buffer)
			}
		})
	}
	for name, f := range fixedSums.All() {
		b.Run("fixed/"+name, func(b *testing.B) {
			var first, second [16]int64
			buffer := new([bands + 512]int32)
			for b.Loop() {
				f(&first, &second, buffer)
			}
		})
	}
	for name, f := range analysisSums.All() {
		b.Run("analysis/"+name, func(b *testing.B) {
			var sums [64]int32
			block := new([512]int16)
			for b.Loop() {
				f(&sums, block)
			}
		})
	}
}
