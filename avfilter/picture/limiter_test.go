// tests of the filters that change each value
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

import "testing"

// TestValueKernels compares the versions with vectors with the plain versions.
func TestValueKernels(t *testing.T) {
	bytes := func(row []uint16) []uint8 {
		values := make([]uint8, len(row))
		for x, v := range row {
			values[x] = uint8(v)
		}
		return values
	}
	sameRows(t, limitBytes, func(f func([]uint8, uint8, uint8), rows [][]uint16, _ int) []uint8 {
		row := bytes(rows[0])
		f(row, 30, 200)
		return row
	})
	sameRows(t, limitWords, func(f func([]uint16, uint16, uint16), rows [][]uint16, limit int) []uint16 {
		row := append([]uint16{}, rows[0]...)
		f(row, uint16(limit/9), uint16(limit/9*8))
		return row
	})
	sameRows(t, addNoise, func(f func([]uint8, []int8), rows [][]uint16, _ int) []uint8 {
		row, noise := bytes(rows[0]), make([]int8, len(rows[1]))
		for x, v := range rows[1] {
			noise[x] = int8(v)
		}
		f(row, noise)
		return row
	})
	sameRows(t, scaleVignette, func(f func([]uint8, []float32, int, *ditherNoise), rows [][]uint16, limit int) []uint8 {
		row, factors, noise := bytes(rows[0]), make([]float32, len(rows[1])), ditherNoise{seed: uint32(limit) << 16, scale: 1.0 / (1 << 32)}
		for x, v := range rows[1] {
			factors[x] = float32(v) / 200
		}
		f(row, factors, 127, &noise)
		f(row, factors, 0, &noise)
		return append(row, uint8(noise.seed))
	})
}
