//go:build goexperiment.simd && (amd64 || arm64)

// AVX2 versions of the hot functions of the AAC encoder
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

package aac

import (
	"math"
	_ "simd/archsimd" // The compiler can then inline the methods of the vectors.

	"github.com/avsuite-go/ffmpeg/internal/vec"
)

func init() {
	supported := vec.HasAVX2()
	toPowers.Add(vec.NameAVX2, toPowersAVX2, supported)
	quantize.Add(vec.NameAVX2, quantizeAVX2, supported)
	followPath.Add(vec.NameAVX2, followPathAVX2, supported)
}

// toPowersAVX2 is the AVX2 version of toPowersPlain.
//
// Parameters: refer to toPowersPlain.
func toPowersAVX2(dst, src []float32) {
	noSign := vec.BroadcastInt32x8(math.MaxInt32)
	i := 0
	for ; i+8 <= len(src); i += 8 {
		v := vec.LoadFloat32x8(src[i:]).AsInt32x8().And(noSign).AsFloat32x8()
		v.Mul(v.Sqrt()).Sqrt().Store(dst[i:])
	}
	vec.ClearUpperHalves()
	toPowersPlain(dst[i:], src[i:])
}

// quantizeAVX2 is the AVX2 version of quantizePlain. The number of coefficients in a band is a multiple of 4.
//
// Parameters: refer to quantizePlain.
func quantizeAVX2(dst []int32, powers []float32, gain, rounding float32, limit int) {
	gains, half, limits := vec.BroadcastFloat32x8(gain), vec.BroadcastFloat32x8(rounding), vec.BroadcastFloat32x8(float32(limit))
	i := 0
	for ; i+8 <= len(powers); i += 8 {
		vec.LoadFloat32x8(powers[i:]).Mul(gains).Add(half).Min(limits).ConvertToInt32().Store(dst[i:])
	}
	if i+4 <= len(powers) {
		vec.LoadFloat32x4(powers[i:]).Mul(gains.GetLo()).Add(half.GetLo()).Min(limits.GetLo()).ConvertToInt32().Store(dst[i:])
		i += 4
	}
	vec.ClearUpperHalves()
	if i < len(powers) {
		quantizePlain(dst[i:], powers[i:], gain, rounding, limit)
	}
}

// followPathAVX2 is the AVX2 version of followPathPlain. It examines 8 candidates of the band at a time.
//
// Parameters: refer to followPathPlain.
func followPathAVX2(costs []float32, origins []uint8, previous, node, edges []float32) {
	largest := vec.BroadcastFloat32x8(math.MaxFloat32)
	for i := 0; i < len(costs); i += 8 {
		best, origin := largest, vec.BroadcastInt32x8(0)
		// The row for the first previous candidate starts at candidates+i. It moves by one number for each candidate.
		rows := edges[candidates+i-len(previous)+1:][:len(previous)+7]
		for j, cost := range previous {
			v := vec.BroadcastFloat32x8(cost).Add(vec.LoadFloat32x8(rows[len(previous)-1-j:]))
			isBetter := v.Less(best)
			best = v.IfElse(isBetter, best)
			origin = vec.BroadcastInt32x8(int32(j)).IfElse(isBetter, origin)
		}
		total := vec.LoadFloat32x8(node[i:]).Add(best)
		best.IfElse(best.Equal(largest), total).Store(costs[i:])
		var numbers [8]int32
		origin.StoreArray(&numbers)
		for k, n := range numbers {
			origins[i+k] = uint8(n)
		}
	}
	vec.ClearUpperHalves()
}
