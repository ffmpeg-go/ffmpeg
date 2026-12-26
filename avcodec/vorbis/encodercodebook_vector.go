//go:build goexperiment.simd && (amd64 || arm64)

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

package vorbis

import (
	"math"

	"github.com/avsuite-go/ffmpeg/internal/vec"
)

func init() { nearest.Add(vec.NameAVX2, nearestAVX2, vec.HasAVX2()) }

// nearestAVX2 is the AVX2 version of [nearest]. It finds the smallest distance in each of the 8 columns of the table, and
// then the first one of these.
//
// Parameters: refer to [nearest].
func nearestAVX2(columns, halves, v []float32) int {
	stride := len(halves)
	smallest, best := vec.BroadcastFloat32x8(math.MaxFloat32), vec.Int32x8{}
	for i := 0; i+8 <= stride; i += 8 {
		distance := vec.LoadFloat32x8(halves[i:])
		for j, x := range v {
			distance = distance.Sub(vec.LoadFloat32x8(columns[j*stride+i:]).Mul(vec.BroadcastFloat32x8(x)))
		}
		isSmaller := distance.Less(smallest)
		smallest = distance.IfElse(isSmaller, smallest)
		best = vec.BroadcastInt32x8(int32(i)).IfElse(isSmaller, best)
	}
	var distances [8]float32
	var groups [8]int32
	smallest.Store(distances[:])
	best.Store(groups[:])
	vec.ClearUpperHalves()

	result, lowest := 0, float32(math.MaxFloat32)
	for lane, distance := range distances {
		if i := int(groups[lane]) + lane; distance < lowest || distance == lowest && i < result {
			result, lowest = i, distance
		}
	}
	return result
}
