// Vector versions of the functions for the filter xpsnr.
// Copyright (c) 2024 Christian R. Helmrich
// Copyright (c) 2024 Christian Lehmann
// Copyright (c) 2024 Christian Stoffers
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

//go:build goexperiment.simd

package picture

import "simd/archsimd"

func init() {
	supported := archsimd.X86.AVX2()
	sumDetails.Add("avx2", sumDetailsAVX2, supported)
	sumWideDetails.Add("avx2", sumWideDetailsAVX2, supported)
	sumHistory.Add("avx2", sumHistoryAVX2, supported)
	sumWideHistory.Add("avx2", sumWideHistoryAVX2, supported)
}

// loadInts loads eight numbers.
//
// Parameters:
//   - src: the numbers.
func loadInts(src []int16) archsimd.Int32x8 { return archsimd.LoadInt16x8(src).ExtendToInt32() }

// addLanes returns the sum of the numbers in a vector. The caller must not use vectors after this function.
//
// Parameters:
//   - v: the vector. Its numbers are not negative.
func addLanes(v archsimd.Int32x8) (sum int) {
	var parts [8]int32
	v.Store(parts[:])
	archsimd.ClearAVXUpperBits()
	for _, part := range parts {
		sum += int(part)
	}
	return sum
}

// factorPair returns a vector that repeats two factors. It is for use with the method DotProductPairs.
//
// Parameters:
//   - a, b: the factors.
func factorPair(a, b int16) archsimd.Int16x16 {
	return archsimd.BroadcastInt32x8(int32(uint32(uint16(a)) | uint32(uint16(b))<<16)).ToBits().ReshapeToUint16s().BitsToInt16()
}

// sumDetailsAVX2 is a version of [sumDetailsPlain].
//
// Parameters: refer to sumDetailsPlain.
func sumDetailsAVX2(plane []int16, block activityBlock) (rest int) {
	sum, twelve := archsimd.Int32x8{}, archsimd.BroadcastInt32x8(12)
	for y := range block.height {
		above, row, below := block.row(plane, y-1, 1), block.row(plane, y, 1), block.row(plane, y+1, 1)
		for len(above) >= 10 && len(row) >= 10 && len(below) >= 10 {
			corners := loadInts(above).Add(loadInts(above[2:])).Add(loadInts(below)).Add(loadInts(below[2:]))
			sides := loadInts(above[1:]).Add(loadInts(below[1:])).Add(loadInts(row)).Add(loadInts(row[2:]))
			sum = sum.Add(loadInts(row[1:]).Mul(twelve).Sub(sides).Sub(sides).Sub(corners).Abs())
			above, row, below = above[8:], row[8:], below[8:]
		}
		rest += rowDetails(above, row, below)
	}
	return addLanes(sum) + rest
}

// sumWideDetailsAVX2 is a version of [sumWideDetailsPlain].
//
// Parameters: refer to sumWideDetailsPlain.
func sumWideDetailsAVX2(plane []int16, block activityBlock) (rest int) {
	var factors [6][3]archsimd.Int16x16
	for i := range wideFactors {
		row := &wideFactors[i]
		factors[i] = [3]archsimd.Int16x16{factorPair(row[0], row[1]), factorPair(row[2], row[3]), factorPair(row[4], row[5])}
	}
	var rows wideRows
	sum := archsimd.Int32x8{}
	for y := 0; y < block.height; y += 2 {
		rows.load(plane, block, y)
		x := 0
		for ; x+20 <= block.width+4; x += 16 {
			difference := archsimd.Int32x8{}
			for i := range rows { // A copy of an array here makes the function much slower, because it uses different vector instructions.
				part, f := rows[i][x:][:20], &factors[i]
				difference = difference.Add(archsimd.LoadInt16x16(part).DotProductPairs(f[0])).
					Add(archsimd.LoadInt16x16(part[2:]).DotProductPairs(f[1])).Add(archsimd.LoadInt16x16(part[4:]).DotProductPairs(f[2]))
			}
			sum = sum.Add(difference.Abs())
		}
		rest += rows.details(x)
	}
	return addLanes(sum) + rest
}

// sumHistoryAVX2 is a version of [sumHistoryPlain].
//
// Parameters: refer to sumHistoryPlain.
func sumHistoryAVX2(h *history, block activityBlock) (rest int) {
	sum, first, second := archsimd.Int32x8{}, archsimd.BroadcastInt32x8(int32(h.factors[0])), archsimd.BroadcastInt32x8(int32(h.factors[1]))
	for y := range block.height {
		now, last, secondLast := block.row(h.now, y, 0), block.row(h.last, y, 0), block.row(h.secondLast, y, 0)
		for len(now) >= 8 && len(last) >= 8 && len(secondLast) >= 8 {
			change := loadInts(now).Add(loadInts(last).Mul(first)).Add(loadInts(secondLast).Mul(second))
			sum = sum.Add(change.Abs())
			now, last, secondLast = now[8:], last[8:], secondLast[8:]
		}
		rest += h.rowChanges(now, last, secondLast)
	}
	return addLanes(sum) + rest
}

// sumWideHistoryAVX2 is a version of [sumWideHistoryPlain].
//
// Parameters: refer to sumWideHistoryPlain.
func sumWideHistoryAVX2(h *history, block activityBlock) (rest int) {
	one, first, second := factorPair(1, 1), factorPair(h.factors[0], h.factors[0]), factorPair(h.factors[1], h.factors[1])
	sum := archsimd.Int32x8{}
	// pairs returns the products of eight pairs of values in a row and in the row below.
	pairs := func(above, below []int16, factor archsimd.Int16x16) archsimd.Int32x8 {
		return archsimd.LoadInt16x16(above).DotProductPairs(factor).Add(archsimd.LoadInt16x16(below).DotProductPairs(factor))
	}
	for y := 0; y < block.height; y += 2 {
		now, last, secondLast := block.row(h.now, y, 0), block.row(h.last, y, 0), block.row(h.secondLast, y, 0)
		nowBelow, lastBelow, secondLastBelow := block.row(h.now, y+1, 0), block.row(h.last, y+1, 0), block.row(h.secondLast, y+1, 0)
		x := 0
		for ; x+16 <= block.width; x += 16 {
			change := pairs(now[x:], nowBelow[x:], one).Add(pairs(last[x:], lastBelow[x:], first)).Add(pairs(secondLast[x:], secondLastBelow[x:], second))
			sum = sum.Add(change.Abs())
		}
		rest += h.groupChanges(block, y, x)
	}
	return addLanes(sum) + rest
}
