// methods to calculate a value between pixels
// Copyright (c) 2019 Eugene Lyapustin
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

// Ported to Go from libavfilter/vf_v360.c in FFmpeg 9.1.

package picture

import (
	"math"

	"github.com/avsuite-go/ffmpeg/internal/libm"
)

// sphereInterpolation is a method to calculate a value between pixels.
type sphereInterpolation struct {
	size    int // The number of pixels in each dimension.
	first   int // The position of the first pixel. The pixel before the position is 0.
	factors func(out *[4]float32, t float32)
}

// sphereInterpolations has the methods of the filter v360. The index is the number of the option interp.
var sphereInterpolations = [...]sphereInterpolation{
	{size: 1},
	{2, 0, func(out *[4]float32, t float32) { out[0], out[1] = 1-t, t }},
	{3, 0, func(out *[4]float32, t float32) {
		out[0], out[1], out[2] = float32(float32((t-1)*(t-2))*.5), float32(-t*(t-2)), float32(float32(t*(t-1))*.5)
	}},
	{4, -1, func(out *[4]float32, t float32) { // A cubic function.
		square := float32(t * t)
		cube := float32(square * t)
		out[0] = -float32(t/3) + float32(square/2) - float32(cube/6)
		out[1] = 1 - float32(t/2) - square + float32(cube/2)
		out[2] = t + float32(square/2) - float32(cube/2)
		out[3] = -float32(t/6) + float32(cube/6)
	}},
	normalized(func(x float32) float32 { // Lanczos.
		x = float32(math.Pi * float64(x))
		if x == 0 {
			return 1
		}
		return float32(libm.Sin32(x)*libm.Sin32(x/2)) / (float32(x*x) / 2)
	}),
	{4, -1, func(out *[4]float32, t float32) { // Splines with 16 points.
		out[0] = float32((float32((float32(float32(-1)/3*t)+.8)*t) - float32(7)/15) * t)
		out[1] = float32((float32((t-float32(9)/5)*t)-.2)*t) + 1
		out[2] = float32((float32((float32(6)/5-t)*t) + .8) * t)
		out[3] = float32((float32((float32(float32(1)/3*t)-.2)*t) - float32(2)/15) * t)
	}},
	normalized(func(x float32) float32 { // Gauss.
		if x == 0 {
			return 1
		}
		return float32(libm.Exp32(float32(float32(-2*x)*x)) * libm.Exp32(float32(-x*x)/2))
	}),
	normalized(mitchellFactor),
}

// normalized returns a method with 4 pixels where the sum of the factors is 1.
//
// Parameters:
//   - factor: returns the factor for a distance between the pixel and the position.
func normalized(factor func(x float32) float32) sphereInterpolation {
	return sphereInterpolation{4, -1, func(out *[4]float32, t float32) {
		sum := float32(0)
		for i := range out {
			out[i] = factor(t - float32(i) + 1)
			sum += out[i]
		}
		for i := range out {
			out[i] /= sum
		}
	}}
}

// mitchellFactor returns the factor for the method of Mitchell and Netravali.
//
// Parameters:
//   - x: the distance.
func mitchellFactor(x float32) float32 {
	const b, c = third, third
	const (
		p0 = (6 - 2*b) / 6
		p2 = (-18 + 12*b + 6*c) / 6
		p3 = (12 - 9*b - 6*c) / 6
		q0 = (8*b + 24*c) / 6
		q1 = (-12*b - 48*c) / 6
		q2 = (6*b + 30*c) / 6
		q3 = (-b - 6*c) / 6
	)
	x = max(x, -x)
	square := float32(x * x)
	switch { // Each result is a product of two polynomials.
	case x < 1:
		first := p0 + float32(square*(p2+float32(x*p3)))
		second := p0 + float32(float32(square*(p2+float32(float32(x*p3)/2)))/4)
		return float32(first * second)
	case x < 2:
		first := q0 + float32(x*(q1+float32(x*(q2+float32(x*q3)))))
		inner := q2 + float32(x/2*q3)
		second := q0 + float32(float32(x*(q1+float32(float32(x*inner)/2)))/2)
		return float32(first * second)
	}
	return 0
}
