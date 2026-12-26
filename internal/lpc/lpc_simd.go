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

package lpc

import (
	"simd"

	"github.com/avsuite-go/ffmpeg/internal/kernel"
)

func init() { autocorrelate.Add("vector", autocorrelateVector, !simd.Emulated()) }

// autocorrelateVector calculates the sums for several distances at the same time.
//
// Parameters: refer to [autocorrelate].
func autocorrelateVector(dst, padded []float64) {
	width := simd.BroadcastFloat64s(0).Len()
	block := 2 * width
	var sums [16]float64
	for lag := 0; lag < len(dst); lag += block {
		near, far := simd.BroadcastFloat64s(1), simd.BroadcastFloat64s(1)
		// The first lane of near is for the distance lag+width-1, and the first lane of far is for lag+block-1.
		late := padded[margin:]
		early := padded[margin-lag-block+1:][:len(late)+block-1]
		for i, v := range late {
			f := simd.BroadcastFloat64s(v)
			e := early[i:]
			far = far.Add(simd.LoadFloat64s(e).Mul(f))
			near = near.Add(simd.LoadFloat64s(e[width:]).Mul(f))
		}
		far.Store(sums[:])
		near.Store(sums[width:])
		for i := lag; i < min(lag+block, len(dst)); i++ {
			dst[i] = sums[block-1-(i-lag)]
		}
	}
	kernel.FinishVectors()
}
