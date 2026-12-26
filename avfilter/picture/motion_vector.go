// Vector versions of the functions for the estimation of movement.
// Copyright (c) 2016 Davinder Singh (DSM_)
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

//go:build goexperiment.simd && (amd64 || arm64)

package picture

import (
	"encoding/binary"

	"github.com/avsuite-go/ffmpeg/internal/vec"
)

func init() { blockDifference.Add(vec.NameAVX2, blockDifferenceAVX2, vec.HasAVX2()) }

// blockDifferenceAVX2 is a version of [blockDifferencePlain].
//
// Parameters: refer to blockDifferencePlain. The size must be a power of two that is not smaller than 8.
func blockDifferenceAVX2(a, b []uint8, strideA, strideB, size int, limit uint64) uint64 {
	const group = 4 // The function compares the sum with the limit after this number of rows.
	sum := vec.Uint64x2{}
	for y := 0; y < size; y += group {
		for i := y; i < y+group; i++ {
			rowA, rowB := a[i*strideA:][:size], b[i*strideB:][:size]
			if size == 8 {
				i++ // One vector contains two rows.
				sum = sum.Add(loadPair(rowA, a[i*strideA:]).SumOf8AbsDiff(loadPair(rowB, b[i*strideB:])))
				continue
			}
			for len(rowA) >= 16 && len(rowB) >= 16 {
				sum = sum.Add(vec.LoadUint8x16(rowA).SumOf8AbsDiff(vec.LoadUint8x16(rowB)))
				rowA, rowB = rowA[16:], rowB[16:]
			}
		}
		if total := sum.GetElem(0) + sum.GetElem(1); total >= limit || y+group == size {
			return total
		}
	}
	return 0
}

// loadPair loads 8 pixels from each of two rows.
//
// Parameters:
//   - first, second: the rows.
func loadPair(first, second []uint8) vec.Uint8x16 {
	return vec.Uint64x2{}.SetElem(0, binary.LittleEndian.Uint64(first)).SetElem(1, binary.LittleEndian.Uint64(second)).ReshapeToUint8s()
}
