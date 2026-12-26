// tests of the neighbor filters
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

package picture

import (
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/avsuite-go/ffmpeg/internal/kernel"
)

// sameSums compares the versions of a function that adds to floating-point numbers with the plain version, for many widths.
//
// Parameters:
//   - t: the test.
//   - table: the versions of the function.
//   - call: calls a version for the given width, and returns the sums. The row is longer than three times the width.
func sameSums[F any, T float32 | float64](t *testing.T, table *kernel.Table[F], call func(f F, row []T, width int) []T) {
	t.Helper()
	random := rand.New(rand.NewPCG(1, 2))
	for width := range 40 {
		row := make([]T, 3*width+40)
		for i := range row {
			row[i] = T(random.Float32()*3 - 1)
		}
		var want []T
		for name, f := range table.All() {
			got := call(f, row, width)
			if name == "plain" {
				want = got
			} else if !slices.Equal(got, want) {
				t.Errorf("%s: the sums for a width of %d are different", name, width)
			}
		}
	}
}

// TestSpanKernels compares the versions with vectors of the filter guided with the plain version.
func TestSpanKernels(t *testing.T) {
	for _, span := range []int{1, 2, 7, 31} {
		sameSums(t, addSpans, func(f func(sums, row []float32), row []float32, width int) []float32 {
			sums := make([]float32, width)
			f(sums, row[:width+span-1])
			return sums
		})
	}
}

// TestProductKernels compares the versions with vectors of the filter greyedge with the plain version.
func TestProductKernels(t *testing.T) {
	for _, factors := range [][]float64{{0.7}, {0.1, 0.3, -0.2}, {1, 2, 3, 4, 5, 6, 7, 8, 9}} {
		sameSums(t, addProducts, func(f func(sums, row, factors []float64), row []float64, width int) []float64 {
			sums := make([]float64, width)
			f(sums, row[:width+len(factors)-1], factors)
			return sums
		})
	}
}

// TestDistanceKernels compares the versions with vectors of the filter colormap with the plain version.
func TestDistanceKernels(t *testing.T) {
	for _, weighted := range []bool{false, true} {
		point := colorPoint{rgbColor{0.2, 0.6, 0.4}, rgbColor{1.1, -0.3, 0.01}, weighted}
		sameSums(t, addDistances, func(f func(sums, in *[3][]float32, point *colorPoint), row []float32, width int) []float32 {
			sums := make([]float32, 3*width)
			f(&[3][]float32{sums[:width], sums[width : 2*width], sums[2*width:]},
				&[3][]float32{row[:width], row[width : 2*width], row[2*width : 3*width]}, &point)
			return sums
		})
	}
}
