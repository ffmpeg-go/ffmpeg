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
//   - x: the angle in radians.
func Sin32(x float32) float32 {
	if x > -0x1p-12 && x < 0x1p-12 {
		return x
	}
	return sine(x, 0)
}

// Cos32 returns the cosine of x with the accuracy of the function cosf in the GNU C Library.
//
// Parameters: refer to Sin32.
func Cos32(x float32) float32 { return sine(x, 1) }

// sine returns the sine of x + quarters*pi/2.
//
// Parameters:
//   - x: the angle in radians.
//   - quarters: the number of quarter turns to add.
func sine(x float32, quarters int) float32 {
	v, turns := float64(x), 0
	if math.Abs(v) >= float64(float32(math.Pi/4)) {
		turns = int(math.Floor(float64(v*(2/math.Pi)) + 0.5))
		if math.Abs(v) < 120 {
			v -= float64(float64(turns) * (math.Pi / 2))
		} else { // Use pi/2 with 106 bits. The function math.FMA gives the exact first product.
			const rest = 0x1.1a62633145c07p-54
			v = math.FMA(-float64(turns), rest, math.FMA(-float64(turns), math.Pi/2, v))
		}
	}
	turns += quarters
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

// arctangentTerms contains the coefficients of a polynomial for numbers from -0.4375 to 0.4375.
var arctangentTerms = [11]float32{
	3.3333334327e-01, -2.0000000298e-01, 1.4285714924e-01, -1.1111110449e-01, 9.0908870101e-02, -7.6918758452e-02,
	6.6610731184e-02, -5.8335702866e-02, 4.9768779427e-02, -3.6531571299e-02, 1.6285819933e-02,
}

// Atan32 returns the arctangent of x with the accuracy of the function atanf in the GNU C Library.
//
// Parameters:
//   - x: the number.
func Atan32(x float32) float32 {
	// The result is the sum of a known angle and the arctangent of a small number.
	var angle, rest float32
	v := float32(math.Abs(float64(x)))
	switch {
	case v < 0x1p-29:
		return x
	case v >= 0x1p25:
		return float32(math.Copysign(math.Pi/2, float64(x)))
	case v < 7.0/16:
	case v < 11.0/16:
		angle, rest, v = 4.6364760399e-01, 5.0121582440e-09, (2*v-1)/(2+v)
	case v < 19.0/16:
		angle, rest, v = 7.8539812565e-01, 3.7748947079e-08, (v-1)/(v+1)
	case v < 39.0/16:
		angle, rest, v = 9.8279368877e-01, 3.4473217170e-08, (v-1.5)/(1+float32(1.5*v))
	default:
		angle, rest, v = 1.5707962513e+00, 7.5497894159e-08, -1/v
	}
	square := v * v
	fourth := square * square
	var sums [2]float32 // The sums for the odd and the even coefficients.
	for i := len(arctangentTerms) - 1; i >= 0; i-- {
		sums[i&1] = arctangentTerms[i] + float32(fourth*sums[i&1])
	}
	part := float32(v * (float32(square*sums[0]) + float32(fourth*sums[1])))
	if angle == 0 {
		v -= part
	} else {
		v = angle - (part - rest - v)
	}
	return float32(math.Copysign(float64(v), float64(x)))
}

// Hypot32 returns the square root of x*x + y*y with the accuracy of the function hypotf in the GNU C Library.
//
// Parameters:
//   - x, y: the lengths of two sides of a triangle with a right angle.
func Hypot32(x, y float32) float32 {
	return float32(math.Sqrt(float64(float64(x)*float64(x)) + float64(float64(y)*float64(y))))
}

// Atan232 returns the angle of the point (x, y) with the accuracy of the function atan2f in the GNU C Library.
//
// Parameters:
//   - y, x: the position of the point. They must be zero or normal numbers. The angle of (0, 0) is 0.
func Atan232(y, x float32) float32 {
	if math.Signbit(float64(y)) { // This includes the negative zero.
		return -Atan232(-y, x)
	}
	if x == 0 && y != 0 {
		return math.Pi / 2
	}
	if y == 0 {
		if math.Signbit(float64(x)) {
			return math.Pi
		}
		return 0
	}
	angle := Atan32(float32(math.Abs(float64(y / x))))
	if x < 0 {
		const rest = -8.7422776573e-08 // The difference between pi and the nearest number.
		return math.Pi - (angle - rest)
	}
	return angle
}
