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

package swscale

import (
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/avsuite-go/ffmpeg/internal/kernel"
)

// checkVariants compares each version of a function with the plain version.
//
// Parameters:
//   - t: the test.
//   - table: the versions of the function.
//   - run: calls one version and returns its output.
func checkVariants[F any, T comparable](t *testing.T, table *kernel.Table[F], run func(f F) []T) {
	t.Helper()
	var want []T
	for name, f := range table.All() {
		got := run(f)
		if want == nil {
			want = got
		} else if !slices.Equal(got, want) {
			t.Fatalf("%s: the output is different from the output of the plain version", name)
		}
	}
}

// randomSamples returns values that use the full range of a type.
//
// Parameters:
//   - random: the source of the values.
//   - count: the number of values.
func randomSamples[T sample | line](random *rand.Rand, count int) []T {
	values := make([]T, count)
	for i := range values {
		values[i] = T(random.Uint32())
	}
	return values
}

// checkLine compares the versions of [scaleLine] with filters of all sizes.
//
// Parameters:
//   - t: the test.
//   - table: the versions of the function.
//   - shift: the shift for the type of the input.
func checkLine[S sample](t *testing.T, table *kernel.Table[func([]int16, []S, *filterBank, int)], shift int) {
	random := rand.New(rand.NewPCG(1, 2))
	for _, algorithm := range []Flags{Point, FastBilinear, Bicubic, Lanczos, Area} {
		for _, sizes := range [][2]int{{64, 64}, {64, 13}, {13, 64}, {200, 101}, {317, 40}, {1920, 77}, {9, 1000}} {
			bank, err := newFilterBank(axis{
				source: sizes[0], target: sizes[1], step: (int64(sizes[0])<<16 + int64(sizes[1])/2) / int64(sizes[1]),
				unity: 1 << 14, algorithm: algorithm, parameters: [2]float64{DefaultParameter, DefaultParameter},
			})
			if err != nil {
				t.Fatal(err)
			}
			if !slices.IsSorted(bank.positions) {
				t.Fatalf("the positions of the filters decrease for %d to %d", sizes[0], sizes[1])
			}
			src := slices.Clip(randomSamples[S](random, sizes[0]))
			checkVariants(t, table, func(f func([]int16, []S, *filterBank, int)) []int16 {
				dst := make([]int16, sizes[1])
				f(dst, src, bank, shift)
				return dst
			})
		}
	}
}

// TestVariants makes sure that the functions with vectors give the same output as the plain functions.
func TestVariants(t *testing.T) {
	t.Run("bytes", func(t *testing.T) { checkLine(t, scaleBytes, 7) })
	t.Run("words", func(t *testing.T) { checkLine(t, scaleWords, 15) })
	random := rand.New(rand.NewPCG(3, 4))
	t.Run("mix", func(t *testing.T) {
		for size := range 12 {
			lines := make([][]int16, size)
			for i := range lines {
				lines[i] = randomSamples[int16](random, 45)
			}
			filter := make([]int16, size)
			for i := range filter {
				filter[i] = int16(random.IntN(1<<12) - 1<<10)
			}
			bias := [8]int32{1, 200, 3000, 40000, 5, 60, 700, 8000}
			checkVariants(t, mixWords, func(f func([]int32, [][]int16, []int16, *[8]int32, int)) []int32 {
				dst := make([]int32, 45)
				f(dst, lines, filter, &bias, size)
				return dst
			})
		}
	})
	t.Run("pack", func(t *testing.T) {
		for _, count := range []int{0, 7, 8, 100} {
			values := randomSamples[int32](random, count)
			for shift := range 25 {
				checkVariants(t, packBytes, func(f func([]byte, []int32, int)) []byte {
					dst := make([]byte, count)
					f(dst, values, shift)
					return dst
				})
			}
		}
	})
}
