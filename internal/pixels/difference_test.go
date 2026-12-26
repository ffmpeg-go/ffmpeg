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

package pixels

import (
	"math/rand/v2"
	"testing"

	"github.com/avsuite-go/ffmpeg/internal/kernel"
)

// sums has the functions to test.
var sums = map[string]*kernel.Table[func(a, b []uint8) uint64]{"differences": sumByteDifferences, "squares": sumByteSquares}

// TestSums compares all versions of the functions with the plain versions.
func TestSums(t *testing.T) {
	random := rand.NewChaCha8([32]byte{})
	for _, size := range []int{0, 1, 31, 32, 33, 100, 1920, 100001} {
		a, b := make([]byte, size), make([]byte, size)
		for _, extreme := range []bool{false, true} {
			if extreme { // These rows have the largest differences.
				for i := range a {
					a[i], b[i] = 0, 255
				}
			} else {
				random.Read(a)
				random.Read(b)
			}
			for kind, table := range sums {
				var want uint64
				for name, f := range table.All() {
					if name == "plain" {
						want = f(a, b)
					}
				}
				for name, f := range table.All() {
					if got := f(a, b); got != want {
						t.Errorf("%s, %s: the sum for %d bytes is %d, want %d", kind, name, size, got, want)
					}
				}
			}
		}
	}
}

// BenchmarkSums measures all versions of the functions.
func BenchmarkSums(b *testing.B) {
	first, second := make([]byte, 1920), make([]byte, 1920)
	for kind, table := range sums {
		for name, f := range table.All() {
			b.Run(kind+"/"+name, func(b *testing.B) {
				b.SetBytes(int64(len(first)))
				for b.Loop() {
					f(first, second)
				}
			})
		}
	}
}

// TestWordDifferences compares all versions of the functions for 16 bits with the largest differences and with random values.
func TestWordDifferences(t *testing.T) {
	random := rand.New(rand.NewPCG(1, 2))
	for _, size := range []int{0, 1, 15, 16, 17, 1920, 600001} {
		a, b := make([]uint16, size), make([]uint16, size)
		for i := range b {
			b[i] = 65535
		}
		for range 2 {
			want := sumDifferences(a, b)
			for name, f := range sumWordDifferences.All() {
				if got := f(a, b); got != want {
					t.Errorf("%s: the sum for %d values is %d, want %d", name, size, got, want)
				}
			}
			for i := range a { // The function for squares supports 15 bits.
				a[i], b[i] = a[i]&(1<<15-1), b[i]&(1<<15-1)
			}
			want = sumSquares(a, b)
			for name, f := range sumWordSquares.All() {
				if got := f(a, b); got != want {
					t.Errorf("%s: the sum of the squares for %d values is %d, want %d", name, size, got, want)
				}
			}
			for i := range a {
				a[i], b[i] = uint16(random.Uint32()), uint16(random.Uint32())
			}
		}
	}
}
