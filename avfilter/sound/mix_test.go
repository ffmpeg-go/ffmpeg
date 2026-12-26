// tests of the filter that mixes audio streams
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

package sound

import (
	"math"
	"math/rand/v2"
	"testing"

	"github.com/ffmpeg-go/ffmpeg/internal/kernel"
)

// testAccumulate compares all versions of a function with the plain version. The versions can round differently.
//
// Parameters:
//   - table: the versions.
//   - tolerance: the largest difference.
func testAccumulate[T float32 | float64](t *testing.T, table *kernel.Table[func(dst, src []T, factor T)], tolerance float64) {
	random := rand.New(rand.NewPCG(1, 2))
	for _, size := range []int{0, 1, 3, 7, 8, 9, 31, 1024} {
		src := make([]T, size)
		for i := range src {
			src[i] = T(random.Float64()*2 - 1)
		}
		want := make([]T, size)
		accumulate(want, src, 0.3)
		accumulate(want, src, 0.7)
		for name, f := range table.All() {
			got := make([]T, size)
			f(got, src, 0.3)
			f(got, src, 0.7)
			for i, v := range got {
				if math.Abs(float64(v-want[i])) > tolerance {
					t.Fatalf("%s: sample %d of %d is %v, want %v", name, i, size, v, want[i])
				}
			}
		}
	}
}

// TestAccumulate tests the functions for the two sample formats.
func TestAccumulate(t *testing.T) {
	testAccumulate(t, accumulateFloat32, 1e-7)
	testAccumulate(t, accumulateFloat64, 1e-15)
}

// BenchmarkAccumulate measures all versions of the function for float32.
func BenchmarkAccumulate(b *testing.B) {
	dst, src := make([]float32, 1024), make([]float32, 1024)
	for name, f := range accumulateFloat32.All() {
		b.Run(name, func(b *testing.B) {
			b.SetBytes(4 * 1024)
			for b.Loop() {
				f(dst, src, 0.5)
			}
		})
	}
}
