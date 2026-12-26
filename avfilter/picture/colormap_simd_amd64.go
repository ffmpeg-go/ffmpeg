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

func init() { addDistances.Add("avx2", addDistancesAVX2, archsimd.X86.AVX2()) }

// addDistancesAVX2 is [addDistancesPlain] with vectors.
//
// Parameters: refer to addDistancesPlain.
func addDistancesAVX2(sums, in *[3][]float32, point *colorPoint) {
	const lanes = 8
	var color, factors [3]archsimd.Float32x8
	for c := range color {
		color[c], factors[c] = archsimd.BroadcastFloat32x8(point.color[c]), archsimd.BroadcastFloat32x8(point.factors[c])
	}
	half, two, three, four := archsimd.BroadcastFloat32x8(0.5), archsimd.BroadcastFloat32x8(2), archsimd.BroadcastFloat32x8(3), archsimd.BroadcastFloat32x8(4)
	red, green, blue := in[0], in[1], in[2]
	sumR, sumG, sumB := sums[0], sums[1], sums[2]
	for len(red) >= lanes && len(green) >= lanes && len(blue) >= lanes && len(sumR) >= lanes && len(sumG) >= lanes && len(sumB) >= lanes {
		first := archsimd.LoadFloat32x8(red)
		r, g, b := first.Sub(color[0]), archsimd.LoadFloat32x8(green).Sub(color[1]), archsimd.LoadFloat32x8(blue).Sub(color[2])
		r, g, b = r.Mul(r), g.Mul(g), b.Mul(b)
		if point.weighted {
			mean := first.Add(color[0]).Mul(half)
			r, g, b = r.Mul(mean.Add(two)), g.Mul(four), b.Mul(three.Sub(mean))
		}
		distance := r.Add(g).Add(b).Sqrt()
		archsimd.LoadFloat32x8(sumR).Add(distance.Mul(factors[0])).Store(sumR)
		archsimd.LoadFloat32x8(sumG).Add(distance.Mul(factors[1])).Store(sumG)
		archsimd.LoadFloat32x8(sumB).Add(distance.Mul(factors[2])).Store(sumB)
		red, green, blue = red[lanes:], green[lanes:], blue[lanes:]
		sumR, sumG, sumB = sumR[lanes:], sumG[lanes:], sumB[lanes:]
	}
	archsimd.ClearAVXUpperBits()
	addDistancesPlain(&[3][]float32{sumR, sumG, sumB}, &[3][]float32{red, green, blue}, point)
}
