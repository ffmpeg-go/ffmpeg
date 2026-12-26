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

import (
	"math"
	"simd/archsimd"
)

func init() { addNearChroma.Add("avx2", addNearChromaAVX2, archsimd.X86.AVX2()) }

// addNearChromaAVX2 is a version of [addNearChromaPlain].
//
// Parameters: refer to addNearChromaPlain.
func addNearChromaAVX2(sums *[3][]int32, center, near *[3][]uint16, s *chromaLimits) {
	// The squares of larger differences need more than 32 bits.
	if s.euclidean && s.total > 200<<6 || len(sums[0]) < 8 {
		addNearChromaPlain(sums, center, near, s)
		return
	}
	total, length := archsimd.BroadcastInt32x8(s.total), archsimd.BroadcastFloat32x8(float32(s.total))
	single := s.single != [3]int32{math.MaxInt32, math.MaxInt32, math.MaxInt32}
	limits := [3]archsimd.Int32x8{archsimd.BroadcastInt32x8(s.single[0]), archsimd.BroadcastInt32x8(s.single[1]), archsimd.BroadcastInt32x8(s.single[2])}
	x := 0
	for ; x+8 <= len(sums[0]); x += 8 {
		luma, blue, red := integers(near[0][x:]), integers(near[1][x:]), integers(near[2][x:])
		a := integers(center[0][x:]).Sub(luma).Abs()
		b := integers(center[1][x:]).Sub(blue).Abs()
		c := integers(center[2][x:]).Sub(red).Abs()
		var similar archsimd.Int32x8
		if s.euclidean {
			similar = a.Mul(a).Add(b.Mul(b)).Add(c.Mul(c)).ConvertToFloat32().Sqrt().Less(length).ToInt32x8()
		} else {
			similar = total.Greater(a.Add(b).Add(c)).ToInt32x8()
		}
		if single {
			similar = similar.And(limits[0].Greater(a).And(limits[1].Greater(b)).And(limits[2].Greater(c)).ToInt32x8())
		}
		// A true comparison is -1.
		archsimd.LoadInt32x8(sums[0][x:]).Sub(similar).Store(sums[0][x:])
		archsimd.LoadInt32x8(sums[1][x:]).Add(blue.And(similar)).Store(sums[1][x:])
		archsimd.LoadInt32x8(sums[2][x:]).Add(red.And(similar)).Store(sums[2][x:])
	}
	archsimd.ClearAVXUpperBits()
	rest, restCenter, restNear := *sums, *center, *near
	for i := range rest {
		rest[i], restCenter[i], restNear[i] = rest[i][x:], restCenter[i][x:], restNear[i][x:]
	}
	addNearChromaPlain(&rest, &restCenter, &restNear, s)
}
