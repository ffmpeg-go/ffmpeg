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

import "testing"

// testSteps returns the steps for eight rows.
//
// Parameters:
//   - rows: the rows.
//   - single, total: refer to [meanSettings].
//   - serial, equal: refer to [meanSteps].
func testSteps(rows [][]uint16, single, total int32, serial, equal bool) *meanSteps {
	m := &meanSteps{steps: make([]meanStep, len(rows)), single: single, total: total, serial: serial, equal: equal}
	for i := range len(rows) / 2 {
		for side := range 2 {
			weight := float32(1)
			if !equal {
				weight = 1 / float32(i+2)
			}
			m.steps[m.index(i, side)] = meanStep{rows[2*i+side], weight, side}
		}
	}
	return m
}

// TestDenoiseKernels compares the versions with vectors of the functions that remove noise or mix rows with the plain versions.
func TestDenoiseKernels(t *testing.T) {
	for mode := range 4 {
		sameRows(t, meanOfRows, func(f func([]uint16, []uint16, *meanSteps), rows [][]uint16, limit int) []uint16 {
			dst := make([]uint16, len(rows[8]))
			f(dst, rows[8], testSteps(rows[:8], int32(limit/2), int32(limit), mode&1 != 0, mode&2 != 0))
			return dst
		})
	}
	sameRows(t, moveSquares, func(f func([]uint32, []uint8, []uint8, []uint8, []uint8), rows [][]uint16, _ int) []uint32 {
		sums := make([]uint32, len(rows[0]))
		f(sums, bytesOf(rows[0]), bytesOf(rows[1]), nil, nil)
		f(sums, bytesOf(rows[2]), bytesOf(rows[3]), bytesOf(rows[0]), bytesOf(rows[1]))
		return sums
	})
	for _, part := range []uint32{1, 64, 127} {
		sameRows(t, mixByteRows, func(f func([]uint8, []uint8, []uint8, uint32), rows [][]uint16, _ int) []uint8 {
			dst := make([]uint8, len(rows[0]))
			f(dst, bytesOf(rows[0]), bytesOf(rows[1]), part)
			return dst
		})
	}
}

// BenchmarkDenoiseKernels measures the functions for a row of 1280 values.
func BenchmarkDenoiseKernels(b *testing.B) {
	rows, dst, sums := randomValues(9, 1280, 255), make([]uint16, 1280), make([]uint32, 1280)
	first, second := bytesOf(rows[0]), bytesOf(rows[1])
	steps := testSteps(rows[:8], 255, 65535, false, true)
	benchmarkVersions(b, "meanOfRows", meanOfRows, func(f func([]uint16, []uint16, *meanSteps)) { f(dst, rows[8], steps) })
	benchmarkVersions(b, "moveSquares", moveSquares, func(f func([]uint32, []uint8, []uint8, []uint8, []uint8)) {
		f(sums, first, second, second, first)
	})
	benchmarkVersions(b, "mixByteRows", mixByteRows, func(f func([]uint8, []uint8, []uint8, uint32)) { f(first, first, second, 50) })
}
