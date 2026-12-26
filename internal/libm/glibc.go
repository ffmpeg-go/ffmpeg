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

package libm

import "math"

// The methods and the constants in this file are from the files s_sinf.c, sincosf_data.c and s_cbrtf.c in the version 2.39
// of the GNU C Library, which is Copyright (C) 1997-2024 Free Software Foundation, Inc. Its license is the LGPL, version 2.1
// or later. Some results are not the nearest numbers. FFmpeg uses these functions, and one bit in a window changes the
// output of a decoder.

// sineTerms and cosineTerms contain the coefficients of polynomials for angles from -pi/4 to pi/4.
var (
	sineTerms   = [3]float64{-0x1.555545995a603p-3, 0x1.1107605230bc4p-7, -0x1.994eb3774cf24p-13}
	cosineTerms = [4]float64{-0x1.ffffffd0c621cp-2, 0x1.55553e1068f19p-5, -0x1.6c087e89a359dp-10, 0x1.99343027bf8c3p-16}
)

// Sin32 returns the sine of x with the accuracy of the function sinf in the GNU C Library.
//
// Parameters:
//   - x: the angle in radians. Its magnitude must be less than 120.
func Sin32(x float32) float32 {
	if x > -0x1p-12 && x < 0x1p-12 {
		return x
	}
	v, turns := float64(x), 0
	if math.Abs(v) >= float64(float32(math.Pi/4)) {
		turns = int(math.Floor(float64(v*(2/math.Pi)) + 0.5))
		v -= float64(float64(turns) * (math.Pi / 2))
	}
	square := float64(v * v)
	var result float64
	if turns&1 == 0 {
		cube, t := float64(v*square), &sineTerms
		result = v + float64(cube*t[0]) + float64(float64(cube*square)*(t[1]+float64(square*t[2])))
	} else {
		fourth, t := float64(square*square), &cosineTerms
		result = 1 + float64(square*t[0]) + float64(fourth*t[1]) + float64(float64(fourth*square)*(t[2]+float64(square*t[3])))
	}
	if turns&2 != 0 {
		result = -result
	}
	return float32(result)
}

// rootFactors contains 2^(i/3) for each i from -2 to 2.
var rootFactors = [5]float64{0.62996052494743658238361, 0.79370052598409973737585, 1, 1.2599210498948731648, 1.5874010519681994748}

// Cbrt32 returns the cube root of x with the accuracy of the function cbrtf in the GNU C Library.
//
// Parameters:
//   - x: the number.
func Cbrt32(x float32) float32 {
	if x == 0 || math.IsNaN(float64(x)) || math.IsInf(float64(x), 0) {
		return x
	}
	fraction, exponent := math.Frexp(math.Abs(float64(x)))
	guess := float32(0.492659620528969547 + float64((0.697570460207922770-float64(0.191502161678719066*fraction))*fraction))
	cube := float64(float32(float32(guess*guess) * guess))
	root := float64(float32(float64(float64(guess)*(cube+2*fraction)) / (2*cube + fraction) * rootFactors[2+exponent%3]))
	return float32(math.Copysign(math.Ldexp(root, exponent/3), float64(x)))
}
