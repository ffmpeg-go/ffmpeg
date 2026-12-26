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
	"math"
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/avsuite-go/ffmpeg/internal/kernel"
)

// randomValues returns rows with random values.
//
// Parameters:
//   - count: the number of rows.
//   - size: the number of values in a row.
//   - limit: the largest value.
func randomValues(count, size, limit int) [][]uint16 {
	random := rand.New(rand.NewPCG(uint64(count), uint64(size)))
	rows := make([][]uint16, count)
	for i := range rows {
		rows[i] = make([]uint16, size)
		for x := range rows[i] {
			rows[i][x] = uint16(random.IntN(limit + 1))
		}
	}
	return rows
}

// sameRows compares all versions of a function with the plain version, for different lengths and depths.
//
// Parameters:
//   - table: the versions.
//   - call: calls a version with nine rows, and returns the result.
func sameRows[F any, T comparable](t *testing.T, table *kernel.Table[F], call func(f F, rows [][]uint16, limit int) []T) {
	t.Helper()
	for _, size := range []int{0, 1, 7, 8, 15, 16, 17, 100} {
		for _, limit := range []int{255, 1023, 65535} {
			rows, want := randomValues(9, size, limit), []T(nil)
			for name, f := range table.All() {
				got := call(f, rows, limit)
				if want == nil {
					want = got
				} else if !slices.Equal(got, want) {
					t.Errorf("%s: %d values with the limit %d are different", name, size, limit)
				}
			}
		}
	}
}

// TestNeighborKernels compares the versions with vectors of the neighbor filters with the plain versions.
func TestNeighborKernels(t *testing.T) {
	weights := []int32{-47, 162, 3, 0, -1, 9, 1 << 20, -8, 5}
	sameRows(t, sumProducts, func(f func([]int32, [][]uint16, []int32), rows [][]uint16, _ int) []int32 {
		sums := make([]int32, len(rows[0]))
		f(sums, rows, weights)
		return sums
	})
	// signed returns differences of two rows.
	signed := func(a, b []uint16) []int32 {
		out := make([]int32, len(a))
		for i := range out {
			out[i] = int32(a[i]) - int32(b[i])
		}
		return out
	}
	sameRows(t, scaleSums, func(f func([]uint16, []int32, float32, float32, float32), rows [][]uint16, limit int) []uint16 {
		dst := make([]uint16, len(rows[0]))
		f(dst, signed(rows[0], rows[1]), 1.3, 20, float32(limit))
		return dst
	})
	sameRows(t, magnitudes, func(f func([]uint16, []int32, []int32, float32, float32, float32, float32), rows [][]uint16, limit int) []uint16 {
		dst := make([]uint16, len(rows[0]))
		f(dst, signed(rows[0], rows[1]), signed(rows[2], rows[3]), 0.5, 1.3, -20, float32(limit))
		return dst
	})
	sameRows(t, compass, func(f func([]uint16, *[8][]uint16, float32, float32, float32), rows [][]uint16, limit int) []uint16 {
		dst := make([]uint16, len(rows[0]))
		f(dst, (*[8][]uint16)(rows), 0.3, 11, float32(limit))
		return dst
	})
	for _, table := range []*kernel.Table[neighborFunction]{smallest, largest, decreaseToMean, increaseToMean} {
		for _, threshold := range []int{1, 100, 65535} {
			sameRows(t, table, func(f neighborFunction, rows [][]uint16, limit int) []uint16 {
				dst := make([]uint16, len(rows[0]))
				f(dst, rows[8], rows[:8], threshold, limit)
				return dst
			})
		}
	}
}

// BenchmarkNeighborKernels measures the functions for a row of 1280 values.
func BenchmarkNeighborKernels(b *testing.B) {
	rows, dst := randomValues(9, 1280, 255), make([]uint16, 1280)
	for name, f := range compass.All() {
		b.Run("compass/"+name, func(b *testing.B) {
			for b.Loop() {
				f(dst, (*[8][]uint16)(rows), 1, 0, 255)
			}
		})
	}
	for name, f := range smallest.All() {
		b.Run("smallest/"+name, func(b *testing.B) {
			for b.Loop() {
				f(dst, rows[8], rows[:8], 255, 255)
			}
		})
	}
	sums := make([]int32, 1280)
	for name, f := range sumProducts.All() {
		b.Run("sumProducts/"+name, func(b *testing.B) {
			for b.Loop() {
				f(sums, rows, []int32{1, 2, 1, 2, 4, 2, 1, 2, 1})
			}
		})
	}
}

// TestGrainKernels compares the versions with vectors of all modes of the filter removegrain with the plain version.
func TestGrainKernels(t *testing.T) {
	for mode := 1; mode <= 24; mode++ {
		sameRows(t, grainRow, func(f func([]uint16, *[3][]uint16, int), rows [][]uint16, limit int) []uint16 {
			if limit > 255 || len(rows[0]) < 3 {
				return nil
			}
			dst := make([]uint16, len(rows[0])-3)
			f(dst, (*[3][]uint16)(rows), mode)
			return dst
		})
	}
}

// TestChromaKernels compares the versions with vectors of the filter chromanr with the plain version.
func TestChromaKernels(t *testing.T) {
	open := [3]int32{math.MaxInt32, math.MaxInt32, math.MaxInt32}
	for _, limits := range []chromaLimits{{300, open, false}, {200, [3]int32{100, 90, 80}, false}, {150, open, true}, {51200, [3]int32{40000, 30000, 50000}, true}} {
		sameRows(t, addNearChroma, func(f func(sums *[3][]int32, center, near *[3][]uint16, s *chromaLimits), rows [][]uint16, _ int) []int32 {
			var sums [3][]int32
			for i := range sums {
				sums[i] = make([]int32, len(rows[0]))
			}
			f(&sums, (*[3][]uint16)(rows), (*[3][]uint16)(rows[3:]), &limits)
			return slices.Concat(sums[:]...)
		})
	}
}
