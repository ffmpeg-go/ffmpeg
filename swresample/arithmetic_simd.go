// audio channel mixing with vectors
// Copyright (c) 2004-2012 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libswresample/rematrix_template.c in FFmpeg 9.1.

//go:build goexperiment.simd

package swresample

import (
	"simd"

	"github.com/avsuite-go/ffmpeg/internal/kernel"
)

func init() {
	hardware := !simd.Emulated()
	mixFloat32.Add("vector", mixFloat32Vector, hardware)
	mixFloat64.Add("vector", mixFloat64Vector, hardware)
}

// mixFloat32Vector is [mixFloat] with vectors.
//
// Parameters: refer to [mixFloat].
func mixFloat32Vector(dst []float32, src [][]float32, weights []float32, start float32) {
	first := simd.BroadcastFloat32s(start)
	width, done := first.Len(), 0
	for ; done+width <= len(dst); done += width {
		sum := first
		for c, plane := range src {
			sum = sum.Add(simd.LoadFloat32s(plane[done:]).Mul(simd.BroadcastFloat32s(weights[c])))
		}
		sum.Store(dst[done:])
	}
	kernel.FinishVectors()
	mixRemainder(dst, src, weights, start, done)
}

// mixFloat64Vector is [mixFloat] with vectors.
//
// Parameters: refer to [mixFloat].
func mixFloat64Vector(dst []float64, src [][]float64, weights []float64, start float64) {
	first := simd.BroadcastFloat64s(start)
	width, done := first.Len(), 0
	for ; done+width <= len(dst); done += width {
		sum := first
		for c, plane := range src {
			sum = sum.Add(simd.LoadFloat64s(plane[done:]).Mul(simd.BroadcastFloat64s(weights[c])))
		}
		sum.Store(dst[done:])
	}
	kernel.FinishVectors()
	mixRemainder(dst, src, weights, start, done)
}

// mixRemainder calculates the samples that do not fill a vector.
//
// Parameters:
//   - dst, src, weights, start: refer to [mixFloat].
//   - done: the number of samples that are ready.
func mixRemainder[T float](dst []T, src [][]T, weights []T, start T, done int) {
	for i := done; i < len(dst); i++ {
		sum := start
		for c, plane := range src {
			sum += T(plane[i] * weights[c])
		}
		dst[i] = sum
	}
}
