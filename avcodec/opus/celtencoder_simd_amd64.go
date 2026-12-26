// Vector code for the CELT encoder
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

package opus

import (
	"math"
	"math/bits"
	"simd/archsimd"

	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	bestPulse.Add("avx", bestPulseAVX, archsimd.X86.AVX())
	roundPulses.Add("avx", roundPulsesAVX, archsimd.X86.AVX())
}

// roundPulsesAVX is a version of [roundPulsesPlain].
//
// Parameters: refer to roundPulsesPlain.
func roundPulsesAVX(s *pulseSearch, y []int32, scale float32) (square, count int32) {
	pixels.PrepareSmallVectors()
	scales, squares, counts := archsimd.BroadcastFloat32x4(scale), archsimd.BroadcastInt32x4(0), archsimd.BroadcastInt32x4(0)
	done := 0
	for ; done+4 <= len(y); done += 4 {
		v := archsimd.LoadFloat32x4(s.sizes[done:])
		rounded := scales.Mul(v).Round()
		n := rounded.ConvertToInt32()
		n.Store(y[done:])
		squares, counts = squares.Add(n.Mul(n)), counts.Add(n)
		rounded.Mul(v).Store(s.temporary[done:])
	}
	for ; done < len(y); done++ {
		v := s.sizes[done]
		n := int32(math.RoundToEven(float64(scale * v)))
		y[done], s.temporary[done] = n, float32(n)*v
		square += n * n
		count += n
	}
	var parts [2][4]int32
	squares.StoreArray(&parts[0])
	counts.StoreArray(&parts[1])
	for i, v := range parts[0] {
		square += v
		count += parts[1][i]
	}
	return square, count
}

// bestPulseAVX is a version of [bestPulsePlain]. It divides, and then it finds the largest quotient. If two quotients are
// almost equal, the rounding has an effect on the selection. Then the function uses bestPulsePlain, so that the result is
// always the same.
//
// Parameters: refer to bestPulsePlain.
func bestPulseAVX(s *pulseSearch, size int, product, square float32) int {
	pixels.PrepareSmallVectors()
	products, squares, largest := archsimd.BroadcastFloat32x4(product), archsimd.BroadcastFloat32x4(square), archsimd.BroadcastFloat32x4(0)
	for i := 0; i < size; i += pulseGroup {
		v := products.Add(archsimd.LoadFloat32x4(s.sizes[i:]))
		v = v.Mul(v).Div(squares.Add(archsimd.LoadFloat32x4(s.changes[i:])))
		v.Store(s.temporary[i:])
		largest = largest.Max(v)
	}
	var parts [pulseGroup]float32
	largest.StoreArray(&parts)
	limit := archsimd.BroadcastFloat32x4(max(parts[0], parts[1], parts[2], parts[3]) * (1 - 0x1p-20))
	best, count := 0, 0
	for i := 0; i < size; i += pulseGroup {
		if near := archsimd.LoadFloat32x4(s.temporary[i:]).Greater(limit).ToBits(); near != 0 {
			best = i + bits.TrailingZeros8(near)
			count += bits.OnesCount8(near)
		}
	}
	if count != 1 || best >= size {
		return bestPulsePlain(s, size, product, square)
	}
	return best
}
