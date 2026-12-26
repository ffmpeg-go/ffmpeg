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

// The methods and the constants in this file are from the files e_acosf.c, e_asinf.c, s_tanh.c, s_tanhf.c, s_expm1.c, s_expm1f.c, s_tanf.c, k_tanf.c and s_erff.c in
// the version 2.39 of the GNU C Library. In the functions for float32, almost all steps are in single precision, and the rounding errors of each step are a part of the
// result. This is the notice of the files:
//
// Copyright (C) 1993 by Sun Microsystems, Inc. All rights reserved.
//
// Developed at SunPro, a Sun Microsystems, Inc. business.
// Permission to use, copy, modify, and distribute this software is freely granted, provided that this notice is preserved.

// horner returns the value of a polynomial.
//
// Parameters:
//   - c: the coefficients, with the constant term first.
//   - x: the variable.
func horner[C, F float32 | float64](c []C, x F) F {
	sum := F(c[len(c)-1])
	for i := len(c) - 2; i >= 0; i-- {
		sum = F(c[i]) + F(x*sum)
	}
	return sum
}

// growth contains the constants for the function expm1 in one precision.
type growth[F float32 | float64] struct {
	terms                    [6]F
	ln2High, ln2Low, inverse F // The two parts of ln(2), and 1/ln(2).
	bits                     int
	smallest                 F // The result for a smaller number is the number.
}

var (
	singleGrowth = growth[float32]{
		terms:   [...]float32{1, -3.3333335072e-02, 1.5873016091e-03, -7.9365076090e-05, 4.0082177293e-06, -2.0109921195e-07},
		ln2High: 6.9313812256e-01, ln2Low: 9.0580006145e-06, inverse: 1.4426950216, bits: 23, smallest: 0x1p-25,
	}
	doubleGrowth = growth[float64]{
		terms: [...]float64{
			1, -3.33333333333331316428e-02, 1.58730158725481460165e-03, -7.93650757867487942473e-05, 4.00821782732936239552e-06, -2.01099218183624371326e-07,
		},
		ln2High: 6.93147180369123816490e-01, ln2Low: 1.90821492927058770002e-10, inverse: 1.44269504088896338700, bits: 20, smallest: 0x1p-54,
	}
)

// expm1 returns e to the power x, minus 1. In single precision, the accuracy is that of the function expm1f in the GNU C Library.
//
// Parameters:
//   - x: the exponent, from -44 to 44.
func (g *growth[F]) expm1(x F) F {
	size := max(x, -x)
	turns, rest := 0, F(0)
	switch {
	case size > 0.5*math.Ln2 && size < 1.5*math.Ln2:
		turns = 1
		if x < 0 {
			turns = -1
		}
	case size > 0.5*math.Ln2:
		half := F(0.5)
		if x < 0 {
			half = -half
		}
		turns = int(F(g.inverse*x) + half)
	case size < g.smallest:
		return x
	}
	if turns != 0 {
		high, low := x-F(F(turns)*g.ln2High), F(F(turns)*g.ln2Low)
		x = high - low
		rest = (high - x) - low
	}
	half := F(0.5 * x)
	square := F(x * half)
	r := horner(g.terms[:], square)
	t := 3 - F(r*half)
	e := F(square * ((r - t) / (6 - F(x*t))))
	if turns == 0 {
		return x - (F(x*e) - square)
	}
	e = F(x*(e-rest)) - rest - square
	scale := F(math.Float64frombits(uint64(0x3ff+turns) << 52))
	switch {
	case turns == -1:
		return F(0.5*(x-e)) - 0.5
	case turns == 1 && x < -0.25:
		return -2 * (e - (x + 0.5))
	case turns == 1:
		return 1 + F(2*(x-e))
	case turns <= -2 || turns > 56:
		return F((1-(e-x))*scale) - 1
	case turns < g.bits:
		return F(((1 - 1/scale) - (e - x)) * scale)
	}
	return F((x - (e + 1/scale) + 1) * scale)
}

// tanh returns the hyperbolic tangent of x.
//
// Parameters:
//   - x: the argument.
func (g *growth[F]) tanh(x F) F {
	size := max(x, -x)
	var result F
	switch {
	case size != size || size < 0x1p-55:
		return x
	case size >= 22:
		result = 1
	case size >= 1:
		result = 1 - 2/(g.expm1(2*size)+2)
	default:
		t := g.expm1(-2 * size)
		result = -t / (t + 2)
	}
	if x < 0 {
		return -result
	}
	return result
}

// Sinh32 returns the hyperbolic sine of x with the accuracy of the function sinhf in the GNU C Library.
//
// Parameters:
//   - x: the argument.
func Sinh32(x float32) float32 {
	size, half := max(x, -x), float32(math.Copysign(.5, float64(x)))
	switch {
	case size != size || size < 0x1p-28:
		return x
	case size >= 22:
		return half * Exp32(size)
	}
	t := singleGrowth.expm1(size)
	if size < 1 {
		return half * (2*t - float32(t*t)/(t+1))
	}
	return half * (t + t/(t+1))
}

// Asinh32 returns the inverse hyperbolic sine of x with the accuracy of the function asinhf in the GNU C Library.
//
// Parameters:
//   - x: the argument.
func Asinh32(x float32) float32 {
	size := max(x, -x)
	root := func(v float32) float32 { return float32(math.Sqrt(float64(v))) }
	square := float32(size * size)
	var result float32
	switch {
	case size != size || size < 0x1p-15:
		return x
	case size > 0x1p15:
		result = Log32(size) + 6.9314718246e-01
	case size > 2:
		result = Log32(2*size + 1/(root(square+1)+size))
	default:
		result = log1p32(size + square/(1+root(1+square)))
	}
	return float32(math.Copysign(float64(result), float64(x)))
}

// logarithmTerms has the coefficients of the function log1pf.
var logarithmTerms = [...]float32{
	6.6666668653e-01, 4.0000000596e-01, 2.8571429849e-01, 2.2222198546e-01, 1.8183572590e-01, 1.5313838422e-01, 1.4798198640e-01,
}

// log1p32 returns the natural logarithm of 1 + x with the accuracy of the function log1pf in the GNU C Library.
//
// Parameters:
//   - x: a number from 2^-15 to 2^20.
func log1p32(x float32) float32 {
	part, rest, power := x, float32(0), 0
	if x >= .41421356 {
		sum := 1 + x
		bits := math.Float32bits(sum)
		power = int(bits>>23) - 127
		if power > 0 {
			rest = 1 - (sum - x)
		} else {
			rest = x - (sum - 1)
		}
		rest /= sum
		exponent := uint32(127)
		if bits &= 1<<23 - 1; bits >= 0x3504f7 {
			power++
			exponent--
		}
		part = math.Float32frombits(bits|exponent<<23) - 1
	}
	high, low := float32(float32(power)*singleGrowth.ln2High), float32(float32(power)*singleGrowth.ln2Low)
	half := float32(float32(.5*part) * part)
	if part == 0 {
		return high + (rest + low)
	}
	if max(part, -part) < 0x1p-20 {
		r := float32(half * (1 - float32(float32(2.0/3)*part)))
		return high - ((r - (low + rest)) - part)
	}
	s := part / (2 + part)
	z := float32(s * s)
	r := float32(s * (half + float32(z*horner(logarithmTerms[:], z))))
	if power == 0 {
		return part - (half - r)
	}
	return high - ((half - (r + (low + rest))) - part)
}

// Tanh32 returns the hyperbolic tangent of x with the accuracy of the function tanhf in the GNU C Library.
//
// Parameters:
//   - x: the argument.
func Tanh32(x float32) float32 { return singleGrowth.tanh(x) }

// Tanh returns the hyperbolic tangent of x. The last two bits can be different from the correct value, as in the GNU C Library.
//
// Parameters:
//   - x: the argument.
func Tanh(x float64) float64 { return doubleGrowth.tanh(x) }

// tangentTerms contains the coefficients of the function tanf.
var tangentTerms = [...]float32{
	3.3333334327e-01, 1.3333334029e-01, 5.3968254477e-02, 2.1869488060e-02, 8.8632395491e-03, 3.5920790397e-03, 1.4562094584e-03,
	5.8804126456e-04, 2.4646313977e-04, 7.8179444245e-05, 7.1407252108e-05, -1.8558637748e-05, 2.5909162108e-05,
}

// Tan32 returns the tangent of x with the accuracy of the function tanf in the GNU C Library.
//
// Parameters:
//   - x: the angle in radians, from -100 to 100.
func Tan32(x float32) float32 {
	if max(x, -x) <= math.Pi/4 {
		return tangent(x, 0, false)
	}
	quarters := math.Round(float64(x) / (math.Pi / 2))
	rest := float64(x) - float64(quarters*(math.Pi/2))
	first := float32(rest)
	return tangent(first, float32(rest-float64(first)), int(quarters)&1 != 0)
}

// tangent returns the tangent of x+rest, or the negative reciprocal of it.
//
// Parameters:
//   - x: the angle, from -pi/4 to pi/4.
//   - rest: the part of the angle that is smaller than the last bit of x.
//   - reciprocal: selects the negative reciprocal.
func tangent(x, rest float32, reciprocal bool) float32 {
	size := max(x, -x)
	if size < 0x1p-13 {
		if reciprocal {
			return -1 / x
		}
		return x
	}
	side, sign := float32(1), float32(1)
	if x < 0 {
		sign = -1
	}
	if reciprocal {
		side = -1
	}
	big := size >= 6.7434e-01
	if big {
		x = (7.8539812565e-01 - float32(sign*x)) + (3.7748947079e-08 - float32(sign*rest))
		rest = 0
		if max(x, -x) < 0x1p-13 {
			return float32(sign * side * (1 - float32(2*side*x)))
		}
	}
	z := float32(x * x)
	w := float32(z * z)
	t := tangentTerms[:]
	r := horner([]float32{t[1], t[3], t[5], t[7], t[9], t[11]}, w)
	v := float32(z * horner([]float32{t[2], t[4], t[6], t[8], t[10], t[12]}, w))
	s := float32(z * x)
	r = rest + float32(z*(float32(s*(r+v))+rest))
	r += float32(t[0] * s)
	w = x + r
	if big {
		return float32(sign * (side - float32(2*(x-(float32(w*w)/(w+side)-r)))))
	}
	if !reciprocal {
		return w
	}
	// The value -1/(x+r) needs more accuracy.
	z = shorten(w)
	v = r - (z - x)
	a := -1 / w
	short := shorten(a)
	s = 1 + float32(short*z)
	return short + float32(a*(s+float32(short*v)))
}

// shorten removes the last 12 bits of the fraction of a number.
//
// Parameters:
//   - x: the number.
func shorten(x float32) float32 { return math.Float32frombits(math.Float32bits(x) &^ 0xfff) }

// Erf32 returns the error function of x with the accuracy of the function erff in the GNU C Library.
//
// Parameters:
//   - x: the argument.
func Erf32(x float32) float32 {
	size := max(x, -x)
	var result float32
	switch {
	case size != size:
		return x
	case size < 0x1p-28:
		return x + float32(1.2837916613e-01*x)
	case size < 0.84375:
		square := float32(x * x)
		return x + float32(x*(horner(erfSmallP[:], square)/horner(erfSmallQ[:], square)))
	case size < 1.25:
		s := size - 1
		result = 8.4506291151e-01 + horner(erfMiddleP[:], s)/horner(erfMiddleQ[:], s)
	case size >= 6:
		result = 1
	default:
		p, q := erfLargeP[:], erfLargeQ[:]
		if math.Float32bits(size) >= 0x4036db6e {
			p, q = erfLargestP[:], erfLargestQ[:]
		}
		s := 1 / float32(size*size)
		ratio := horner(p, s) / horner(q, s)
		z := shorten(size)
		r := float32(Exp32(float32(-z*z)-0.5625) * Exp32(float32((z-size)*(z+size))+ratio))
		result = 1 - r/size
	}
	if x < 0 {
		return -result
	}
	return result
}

// Asin32 returns the arc sine of x with the accuracy of the function asinf in the GNU C Library.
//
// Parameters:
//   - x: the sine.
func Asin32(x float32) float32 {
	const (
		high    = float32(1.57079637050628662109375)
		low     = float32(-4.37113900018624283e-8)
		quarter = float32(0.785398185253143310546875)
	)
	// series returns the rest of the Taylor series for the square of a number.
	series := func(t float32) float32 {
		v := 2.417951451e-2 + float32(t*4.216630880e-2)
		v = 4.547037598e-2 + float32(t*v)
		v = 7.495297643e-2 + float32(t*v)
		return float32(t * (1.666675248e-1 + float32(t*v)))
	}
	size := max(x, -x)
	switch {
	case size == 1:
		return float32(x*high) + float32(x*low)
	case !(size < 1):
		return float32(math.NaN())
	case size < 0x1p-27:
		return x
	case size < .5:
		return x + float32(x*series(float32(x*x)))
	}
	t := float32((1 - size) * .5)
	p, root := series(t), float32(math.Sqrt(float64(t)))
	var v float32
	if math.Float32bits(size) >= 0x3f79999a {
		v = high - (float32(2*(root+float32(root*p))) - low)
	} else {
		w := math.Float32frombits(math.Float32bits(root) &^ 0xfff)
		c := (t - float32(w*w)) / (root + w)
		p = float32(float32(2*root)*p) - (low - float32(2*c))
		v = quarter - (p - (quarter - float32(2*w)))
	}
	if x < 0 {
		return -v
	}
	return v
}

// Acos32 returns the arc cosine of x with the accuracy of the function acosf in the GNU C Library.
//
// Parameters:
//   - x: the cosine.
func Acos32(x float32) float32 {
	const (
		halfTurn = float32(3.1415925026e+00)
		high     = float32(1.5707962513e+00) // One half of halfTurn, and the rest of the exact value.
		low      = float32(7.5497894159e-08)
	)
	numerator := [...]float32{1.6666667163e-01, -3.2556581497e-01, 2.0121252537e-01, -4.0055535734e-02, 7.9153501429e-04, 3.4793309169e-05}
	denominator := [...]float32{1, -2.4033949375e+00, 2.0209457874e+00, -6.8828397989e-01, 7.7038154006e-02}
	// rest returns the relative difference between a small angle and its sine. Its parameter is the square of the sine.
	rest := func(t float32) float32 { return float32(t*horner(numerator[:], t)) / horner(denominator[:], t) }
	size := max(x, -x)
	switch {
	case x == 1:
		return 0
	case x == -1:
		return halfTurn + float32(2*low)
	case !(size < 1):
		return float32(math.NaN())
	case size <= 0x1p-26:
		return high + low
	case size < .5:
		return high - (x - (low - float32(x*rest(float32(x*x)))))
	}
	t := float32((1 - size) * .5)
	root, r := float32(math.Sqrt(float64(t))), rest(t)
	if x < 0 {
		return halfTurn - float32(2*(root+(float32(r*root)-low)))
	}
	top := math.Float32frombits(math.Float32bits(root) &^ 0xfff)
	c := (t - float32(top*top)) / (root + top)
	return float32(2 * (top + (float32(r*root) + c)))
}
