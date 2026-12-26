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

import "github.com/avsuite-go/ffmpeg/internal/vec"

func init() { addProducts.Add(vec.NameAVX2, addProductsAVX2, vec.HasAVX2()) }

// addProductsAVX2 is [addProductsPlain] with vectors.
//
// Parameters: refer to addProductsPlain.
func addProductsAVX2(sums, row, factors []float64) {
	for len(sums) >= 4 && len(row) >= len(factors)+3 {
		sum := vec.LoadFloat64x4(sums)
		part := row
		for _, factor := range factors {
			if len(part) < 4 {
				break // This does not occur. It removes the check of the index.
			}
			sum = sum.Add(vec.LoadFloat64x4(part).Mul(vec.BroadcastFloat64x4(factor)))
			part = part[1:]
		}
		sum.Store(sums)
		sums, row = sums[4:], row[4:]
	}
	vec.ClearUpperHalves()
	addProductsPlain(sums, row, factors)
}
