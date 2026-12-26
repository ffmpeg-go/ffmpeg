// Tests and benchmarks for hot functions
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

// Package kerneltest compares the versions of hot functions on blocks of pixels, and measures their speed.
package kerneltest

import (
	"bytes"
	"math/rand/v2"
	"testing"

	"github.com/avsuite-go/ffmpeg/internal/kernel"
)

const (
	Stride = 48 // The distance between two rows of the pixels.
	rows   = 20
)

// Call calls one version of a function. It returns the result, which is zero if the function only writes pixels.
//
// Parameters:
//   - dst: the pixels that the function can change.
//   - a, b: the inputs.
//   - words: a block that the function can change.
type Call func(dst, a, b []byte, words *[64]int16) int

// Case is one function with all its versions. The plain version is first.
type Case struct {
	name     string
	versions []version
}

// version is one version of a function.
type version struct {
	name string
	call Call
}

// NewCase converts the table of a function.
//
// Parameters:
//   - name: the name of the function.
//   - table: the versions.
//   - bind: makes the call for a version.
func NewCase[F any](name string, table *kernel.Table[F], bind func(f F) Call) Case {
	c := Case{name: name}
	for name, f := range table.All() {
		c.versions = append(c.versions, version{name, bind(f)})
	}
	return c
}

// randomPixels returns pixels that are random, that are mostly the smallest and the largest value, or that are similar.
//
// Parameters:
//   - random: the source of the numbers.
func randomPixels(random *rand.Rand) []byte {
	pixels, kind, base := make([]byte, Stride*rows), random.IntN(3), random.IntN(240)
	for i := range pixels {
		switch kind {
		case 0:
			pixels[i] = byte(random.Uint32())
		case 1:
			pixels[i] = byte(-(random.Uint32() & 1))
		default:
			pixels[i] = byte(base + random.IntN(16))
		}
	}
	return pixels
}

// randomBlock returns coefficients or differences. Many of the coefficients are zero in some of the blocks.
//
// Parameters:
//   - random: the source of the numbers.
func randomBlock(random *rand.Rand) (b [64]int16) {
	limit, share := 1<<random.IntN(12), 1+random.IntN(8)
	for i := range b {
		if random.IntN(share) == 0 {
			b[i] = int16(random.IntN(2*limit) - limit)
		}
	}
	return b
}

// Compare compares the vector code with the plain code.
//
// Parameters:
//   - t: the test.
//   - cases: the functions.
func Compare(t *testing.T, cases []Case) {
	for _, c := range cases {
		for _, v := range c.versions[1:] {
			random := rand.New(rand.NewPCG(1, 2))
			for range 300 {
				a, b, got, gotWords := randomPixels(random), randomPixels(random), randomPixels(random), randomBlock(random)
				want, wantWords := bytes.Clone(got), gotWords
				result, expected := v.call(got, a, b, &gotWords), c.versions[0].call(want, a, b, &wantWords)
				if result != expected || !bytes.Equal(got, want) || gotWords != wantWords {
					t.Fatalf("%s, %s: the result is different from the plain version (%d and %d)", c.name, v.name, result, expected)
				}
			}
		}
	}
}

// Benchmark measures the speed of all versions.
//
// Parameters:
//   - b: the benchmark.
//   - cases: the functions.
func Benchmark(b *testing.B, cases []Case) {
	random := rand.New(rand.NewPCG(1, 2))
	first, second, dst, words := randomPixels(random), randomPixels(random), randomPixels(random), randomBlock(random)
	for _, c := range cases {
		for _, v := range c.versions {
			b.Run(c.name+"/"+v.name, func(b *testing.B) {
				changed := new([64]int16)
				for b.Loop() {
					*changed = words
					v.call(dst, first, second, changed)
				}
			})
		}
	}
}
