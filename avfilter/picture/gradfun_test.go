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
	"slices"
	"testing"

	"github.com/avsuite-go/ffmpeg/internal/kernel"
)

// bytesOf returns the low bytes of values.
//
// Parameters:
//   - rows: the values. The result has them one after the other.
func bytesOf(rows ...[]uint16) (out []uint8) {
	for _, row := range rows {
		for _, v := range row {
			out = append(out, uint8(v))
		}
	}
	return out
}

// TestGradientKernels compares the versions with vectors of the functions of gradfun with the plain versions.
func TestGradientKernels(t *testing.T) {
	sameRows(t, addBlocks, func(f func([]uint16, []uint16, []uint16, []uint8, []uint8), rows [][]uint16, _ int) []uint16 {
		change, sums := make([]uint16, len(rows[0])), slices.Clone(rows[1])
		f(change, sums, rows[2], bytesOf(rows[3], rows[4]), bytesOf(rows[5], rows[6]))
		return append(change, sums...)
	})
	for _, threshold := range []int32{512, 27306, 64250} {
		sameRows(t, fixGradient, func(f func([]uint8, []uint16, *[8]uint16, int32), rows [][]uint16, limit int) []uint8 {
			row, mean := bytesOf(rows[0]), slices.Clone(rows[1])
			for x := range mean {
				mean[x] = uint16(int(mean[x]) * 32640 / limit)
			}
			f(row, mean, &gradientPattern[3], threshold)
			return row
		})
	}
}

// BenchmarkGradientKernels measures the functions for a row of 1280 values.
func BenchmarkGradientKernels(b *testing.B) {
	rows := randomValues(4, 1280, 255)
	first, second := bytesOf(rows[0]), bytesOf(rows[1])
	benchmarkVersions(b, "addBlocks", addBlocks, func(f func([]uint16, []uint16, []uint16, []uint8, []uint8)) {
		f(rows[2][:640], rows[2][640:], rows[3][:640], first, second)
	})
	benchmarkVersions(b, "fixGradient", fixGradient, func(f func([]uint8, []uint16, *[8]uint16, int32)) {
		f(first, rows[3], &gradientPattern[0], 27306)
	})
}

// benchmarkVersions measures each version of a function.
//
// Parameters:
//   - name: the name of the function.
//   - table: the versions.
//   - call: calls a version.
func benchmarkVersions[F any](b *testing.B, name string, table *kernel.Table[F], call func(f F)) {
	for version, f := range table.All() {
		b.Run(name+"/"+version, func(b *testing.B) {
			for b.Loop() {
				call(f)
			}
		})
	}
}
