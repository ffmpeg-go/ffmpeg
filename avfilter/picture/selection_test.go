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
	"fmt"
	"slices"
	"testing"
)

// TestRankSelection compares the sorting network with a sort of each column.
func TestRankSelection(t *testing.T) {
	for _, count := range []int{2, 3, 4, 7, 9, 16, 25, 49, 255} {
		const width = 40
		rows, column := randomValues(count, width, 1000), make([]uint16, count)
		for _, rank := range []int{0, count / 2, count - 1} {
			got := newRankSelection(sortWords.Best, count, width, rank).find(rows)[rank]
			for x := range width {
				for i, row := range rows {
					column[i] = row[x]
				}
				slices.Sort(column)
				if got[x] != column[rank] {
					t.Fatalf("%d rows, rank %d: got %d, want %d", count, rank, got[x], column[rank])
				}
			}
		}
	}
}

// TestSharpenKernels compares the versions of the functions for a row with the plain versions.
func TestSharpenKernels(t *testing.T) {
	sameRows(t, sharpenRow, func(f func([]uint16, *[3][]uint16, float32, int), rows [][]uint16, limit int) []uint16 {
		dst := make([]uint16, max(len(rows[0])-2, 0))
		if len(dst) > 0 {
			f(dst, (*[3][]uint16)(rows), -4.5, limit)
		}
		return dst
	})
	sameRows(t, sortWords, func(f func(low, high, a, b []uint16), rows [][]uint16, _ int) []uint16 {
		size := len(rows[0])
		dst := make([]uint16, 2*size)
		f(dst[:size], dst[size:], rows[0], rows[1])
		return dst
	})
}

// BenchmarkMedian measures the algorithms of the filter median for a row of 1280 values. The result shows for which size of the rectangle
// each one is the fastest.
func BenchmarkMedian(b *testing.B) {
	const width = 1280
	dst := make([]uint16, width)
	for _, depth := range []int{8, 10, 12, 16} {
		for _, size := range []int{3, 5, 7, 9, 15, 31, 127} {
			rows, rank := randomValues(size+2, width+size-1, 1<<depth-1), size*size/2
			algorithms := map[string]medianRowFunction{"window": newSlidingHistogram(depth, size, rank).filter}
			if size <= 7 {
				algorithms["network"] = networkMedian(size, size, width, rank)
			}
			if depth <= 12 {
				algorithms["columns"] = newColumnHistograms(depth, width, size/2, rank).filter
			}
			for name, f := range algorithms {
				b.Run(fmt.Sprintf("%s/%d/%d", name, depth, size), func(b *testing.B) {
					rows := rows
					if name != "columns" {
						rows = rows[:size]
					}
					for b.Loop() {
						f(dst, rows)
						rows[0], rows[size-1] = rows[size-1], rows[0] // The columns must not stay the same.
					}
				})
			}
		}
	}
}
