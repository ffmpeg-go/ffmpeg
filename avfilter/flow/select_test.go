// tests of the filters that select frames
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

package flow

import (
	"math/rand/v2"
	"testing"
)

// TestSumByteDifferences compares all versions of the function with the plain version.
func TestSumByteDifferences(t *testing.T) {
	random := rand.NewChaCha8([32]byte{})
	for _, size := range []int{0, 1, 31, 32, 33, 100, 1920} {
		a, b := make([]byte, size), make([]byte, size)
		random.Read(a)
		random.Read(b)
		want := sumDifferences(a, b)
		for name, f := range sumByteDifferences.All() {
			if got := f(a, b); got != want {
				t.Errorf("%s: the sum for %d bytes is %d, want %d", name, size, got, want)
			}
		}
	}
}

// BenchmarkSumByteDifferences measures all versions of the function.
func BenchmarkSumByteDifferences(b *testing.B) {
	first, second := make([]byte, 1920), make([]byte, 1920)
	for name, f := range sumByteDifferences.All() {
		b.Run(name, func(b *testing.B) {
			b.SetBytes(int64(len(first)))
			for b.Loop() {
				f(first, second)
			}
		})
	}
}
