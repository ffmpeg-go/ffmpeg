// tests of the functions for edges and measurements
// Copyright (c) 2012-2014 Clément Bœsch <u pkh me>
// Copyright (c) 2021 Thilo Borgmann <thilo.borgmann _at_ mail.de>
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
	"testing"

	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/kernel"
)

// rowBytes returns the low bytes of rows.
//
// Parameters:
//   - rows: the rows.
func rowBytes(rows [][]uint16) [][]uint8 {
	out := make([][]uint8, len(rows))
	for i, row := range rows {
		out[i] = make([]uint8, len(row))
		convertRow(out[i], row)
	}
	return out
}

// TestEdgeKernels compares the versions with vectors of the edge functions with the plain versions.
func TestEdgeKernels(t *testing.T) {
	sameRows(t, smoothRow, func(f func([]uint8, [][]uint8), rows [][]uint16, limit int) []uint8 {
		in := rowBytes(rows)
		if limit == 1023 { // This is the largest sum.
			for _, row := range in {
				for x := range row {
					row[x] = 255
				}
			}
		}
		dst := make([]uint8, len(in[0]))
		f(dst, in[:5])
		return dst
	})
	sameRows(t, sumChanges, func(f func([]uint16, []int16, []int16, []uint8, []uint8, []uint8), rows [][]uint16, _ int) []int {
		in, size := rowBytes(rows), len(rows[0])
		sums, across, down := make([]uint16, size), make([]int16, size), make([]int16, size)
		f(sums, across, down, in[0], in[1], in[2])
		out := make([]int, 0, 3*size)
		for x := range size {
			out = append(out, int(sums[x]), int(across[x]), int(down[x]))
		}
		return out
	})
}

// TestMeasurementKernels compares the versions with vectors of the measurements with the plain versions.
func TestMeasurementKernels(t *testing.T) {
	sameRows(t, secondByteDifferences, func(f func(a, b, c []byte) int64, rows [][]uint16, _ int) []int64 {
		in := rowBytes(rows)
		return []int64{f(in[0], in[1], in[2])}
	})
	sameRows(t, secondWordDifferences, func(f func(a, b, c []byte) int64, rows [][]uint16, _ int) []int64 {
		in := [3][]byte{}
		for i := range in {
			for _, v := range rows[i] {
				in[i] = append(in[i], byte(v), byte(v>>8))
			}
		}
		return []int64{f(in[0], in[1], in[2])}
	})
	sameRows(t, byteExtremes, func(f func([]uint8) (uint8, uint8), rows [][]uint16, _ int) []uint8 {
		if len(rows[0]) == 0 {
			return []uint8{0}
		}
		low, high := f(rowBytes(rows)[0])
		return []uint8{low, high}
	})
	sameRows(t, wordExtremes, func(f func([]uint16) (uint16, uint16), rows [][]uint16, _ int) []uint16 {
		if len(rows[0]) == 0 {
			return []uint16{0}
		}
		low, high := f(rows[0])
		return []uint16{low, high}
	})
}

// TestFieldMatchKernels compares the versions with vectors of the functions of the filter fieldmatch with the plain versions.
func TestFieldMatchKernels(t *testing.T) {
	sameRows(t, absoluteDifferences, func(f func(dst, a, b []uint8), rows [][]uint16, _ int) []uint8 {
		in, dst := rowBytes(rows), make([]uint8, len(rows[0]))
		f(dst, in[0], in[1])
		return dst
	})
	for _, threshold := range []int{0, 9, 60, 255} {
		sameRows(t, findCombs, func(f func([]uint8, *[5][]uint8, int), rows [][]uint16, _ int) []uint8 {
			in, dst := rowBytes(rows), make([]uint8, len(rows[0]))
			f(dst, (*[5][]uint8)(in[:5]), threshold)
			return dst
		})
	}
}

// TestChooseKernels compares the versions with vectors of the functions of the filter morpho with the plain versions.
func TestChooseKernels(t *testing.T) {
	for _, table := range []*kernel.Table[chooseFunction[uint8]]{lowerBytes, higherBytes} {
		sameRows(t, table, func(f chooseFunction[uint8], rows [][]uint16, _ int) []uint8 {
			in := rowBytes(rows)
			f(in[0], in[0], in[1])
			return in[0]
		})
	}
	for _, table := range []*kernel.Table[chooseFunction[uint16]]{lowerWords, higherWords} {
		sameRows(t, table, func(f chooseFunction[uint16], rows [][]uint16, _ int) []uint16 {
			dst := make([]uint16, len(rows[0]))
			f(dst, rows[0], rows[1])
			return dst
		})
	}
}

// TestActivityKernels compares the versions with vectors of the functions for the filter xpsnr with the plain versions.
func TestActivityKernels(t *testing.T) {
	// The planes have eight rows. The block has all values that are not in the border.
	const height, border = 8, 2
	prepare := func(rows [][]uint16) (h history, block activityBlock) {
		width := len(rows[0]) &^ 1
		for i, plane := range []*[]int16{&h.now, &h.last, &h.secondLast} {
			*plane = make([]int16, width*height)
			for x := range *plane {
				(*plane)[x] = int16(rows[(x/width+i)%len(rows)][x%width])
			}
		}
		h.factors = [2]int16{-2, 1}
		if width > 2*border {
			block = activityBlock{border*width + border, width, width - 2*border, height - 2*border}
		}
		return h, block
	}
	for _, table := range []*kernel.Table[func([]int16, activityBlock) int]{sumDetails, sumWideDetails} {
		sameRows(t, table, func(f func([]int16, activityBlock) int, rows [][]uint16, _ int) []int {
			h, block := prepare(rows)
			return []int{f(h.now, block)}
		})
	}
	for _, table := range []*kernel.Table[func(*history, activityBlock) int]{sumHistory, sumWideHistory} {
		sameRows(t, table, func(f func(*history, activityBlock) int, rows [][]uint16, _ int) []int {
			h, block := prepare(rows)
			return []int{f(&h, block)}
		})
	}
}

// TestBlockDifferenceKernels compares the versions of the function that compares two blocks.
func TestBlockDifferenceKernels(t *testing.T) {
	const strideA, strideB = 70, 65
	rows := rowBytes(randomValues(2, strideA*64, 255))
	for _, size := range []int{8, 16, 32, 64} {
		full := blockDifferencePlain(rows[0], rows[1], strideA, strideB, size, 1<<63)
		for name, f := range blockDifference.All() {
			for _, limit := range []uint64{1, full / 2, full, full + 1} {
				if got := f(rows[0], rows[1], strideA, strideB, size, limit); got < limit != (full < limit) || got < limit && got != full {
					t.Errorf("%s: the difference of blocks with the width %d is %d, want %d with the limit %d", name, size, got, full, limit)
				}
			}
		}
	}
}

// TestBlockMixerKernels compares the versions with vectors of the functions for the filter minterpolate with the plain versions.
func TestBlockMixerKernels(t *testing.T) {
	// widen returns numbers with 32 bits that are not larger than a limit.
	widen := func(row []uint16, limit uint32) []uint32 {
		wide := make([]uint32, len(row))
		for i, v := range row {
			wide[i] = uint32(v) * 60001 % (limit + 1)
		}
		return wide
	}
	for _, part := range []int{1, 300, wholeTime - 1} {
		sameRows(t, addMixedRow, func(f func(sums, weights []uint32, a, b []uint8, part int), rows [][]uint16, _ int) []uint32 {
			bytes, sums := rowBytes(rows), widen(rows[0], 1<<30)
			f(sums, widen(rows[1], 255), bytes[2], bytes[3], part)
			return sums
		})
		sameRows(t, mixTimeRows, func(f func(dst, a, b []uint8, part int), rows [][]uint16, _ int) []uint8 {
			bytes := rowBytes(rows)
			f(bytes[0], bytes[1], bytes[2], part)
			return bytes[0]
		})
	}
	sameRows(t, divideRow, func(f func(dst []uint8, sums, totals []uint32), rows [][]uint16, _ int) []uint8 {
		// The sums contain exact multiples and the numbers near them, because the rounding is different there.
		sums, totals := make([]uint32, len(rows[0])), widen(rows[1], 16*255)
		for i := range sums {
			sums[i] = max(uint32(rows[0][i]%255)*totals[i]*wholeTime+totals[i]*wholeTime/2+uint32(i%3), 1) - 1
		}
		dst := make([]uint8, len(sums))
		f(dst, sums, totals)
		for i, total := range totals {
			if total == 0 {
				dst[i] = 0
			}
		}
		return dst
	})
}

// TestMixWordsKernels compares the versions with vectors of the functions for the filter colorspace with the plain versions.
func TestMixWordsKernels(t *testing.T) {
	signed := func(row []uint16) []int16 { return avutil.View[int16](avutil.Bytes(row)) }
	sameRows(t, meanWords, func(f func(dst, a, b []int16), rows [][]uint16, _ int) []int16 {
		dst := make([]int16, len(rows[0])/2)
		f(dst, signed(rows[0]), signed(rows[1]))
		return dst
	})
	sameRows(t, repeatWords, func(f func(dst, src []int16), rows [][]uint16, _ int) []int16 {
		dst := make([]int16, 2*len(rows[0]))
		f(dst, signed(rows[0]))
		return dst
	})
	for _, m := range []wordMix{
		{factors: [3]int16{9000, -20000, 32767}, round: 12345, shift: 14, low: -32768, high: 32767},
		{factors: [3]int16{-32768, 300, 1000}, round: 1 << 20, shift: 21, offset: 128, low: 0, high: 255},
		{factors: [3]int16{16384, 0, 28000}, round: -5 << 20, shift: 7, offset: 16, low: 0, high: 4095},
	} {
		sameRows(t, mixWords, func(f func(dst, a, b, c []int16, m *wordMix), rows [][]uint16, _ int) []int16 {
			var in [3][]int16
			for i := range in {
				in[i] = signed(rows[i])
			}
			dst := make([]int16, len(rows[0]))
			f(dst, in[0], in[1], in[2], &m)
			return dst
		})
	}
}
