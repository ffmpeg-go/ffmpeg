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

// Package libm contains mathematical functions with more accuracy than the package math.
//
// FFmpeg uses these functions to make its filters and tables. The last bit of a result can change the output.
// The results here are the double-precision numbers that are nearest to the correct values, with very few
// exceptions. The C library has almost the same accuracy. But the package math often has a different last bit.
//
// Most functions are slow. Use them to make tables. For each sample, use [FastExp] or the functions for float32.
package libm

import "math"

// double is the sum of two numbers. The low part is smaller than the last bit of the high part. This gives
// approximately 106 bits of precision.
//
// These calculations are correct only if the program rounds each result. On some processors, Go can join a
// multiplication and an addition to one fused operation, which does not round the product. An explicit conversion to
// float64 prevents this. The functions convert their parameters because the compiler can put them into their callers.
type double struct{ high, low float64 }

// twoSum returns the exact sum of two numbers.
func twoSum(a, b float64) double {
	a, b = float64(a), float64(b)
	s := a + b
	v := s - a
	return double{s, (a - (s - v)) + (b - v)}
}

// twoProduct returns the exact product of two numbers.
func twoProduct(a, b float64) double {
	p := float64(a * b)
	return double{p, math.FMA(a, b, -p)}
}

// add returns x + y.
func (x double) add(y double) double {
	s := twoSum(x.high, y.high)
	return twoSum(s.high, s.low+(x.low+y.low))
}

// mul returns x * y.
func (x double) mul(y double) double {
	p := twoProduct(x.high, y.high)
	return twoSum(p.high, p.low+(float64(x.high*y.low)+float64(x.low*y.high)))
}

// div returns x / n.
func (x double) div(n float64) double {
	q := float64(x.high / n)
	p := twoProduct(q, n)
	return twoSum(q, ((x.high-p.high)-p.low+float64(x.low))/n)
}

// These constants have three parts, so that a product with a large integer is still accurate.
var (
	halfPi = [3]float64{0x1.921fb54442d18p+0, 0x1.1a62633145c07p-54, -0x1.f1976b7ed8fbcp-110}
	ln2    = [3]float64{0x1.62e42fefa39efp-1, 0x1.abc9e3b39803fp-56, 0x1.7b57a079a1934p-111}
)

// reduce returns x - n*c.
//
// Parameters:
//   - x: the number.
//   - n: an integer.
//   - c: the constant.
func reduce(x, n float64, c [3]float64) double {
	r := double{x, 0}
	for _, part := range c {
		r = r.add(twoProduct(-n, part))
	}
	return r
}

// series returns the sum of a Taylor series. Each term is the term before it, multiplied by x and divided by
// two integers.
//
// Parameters:
//   - first: the first term.
//   - x: the multiplier.
//   - n: the first of the integers.
//   - step: 1 to divide only by n, or 2 to divide by n and n+1.
func series(first, x double, n, step int) double {
	sum, term := first, first
	for term.high != 0 && math.Abs(term.high) > math.Abs(sum.high)*0x1p-110 {
		term = term.mul(x).div(float64(n))
		if step == 2 {
			term = term.div(float64(n + 1))
		}
		n += step
		sum = sum.add(term)
	}
	return sum
}

// taylor has the coefficients of a Taylor series after the first term. The first two have more accuracy.
type taylor struct {
	exact [2]double
	rest  [8]float64
}

// The variable of these series is the negative square of the angle.
var (
	sineSeries = taylor{
		[2]double{{0x1.5555555555555p-3, 0x1.5555555555555p-57}, {0x1.1111111111111p-7, 0x1.1111111111111p-63}},
		[8]float64{1. / 5040, 1. / 362880, 1. / 39916800, 1. / 6227020800, 1. / 1307674368000, 1. / 355687428096000, 1. / 121645100408832000, 1. / 51090942171709440000},
	}
	cosineSeries = taylor{
		[2]double{{0x1.0000000000000p-1, 0x0.0p+0}, {0x1.5555555555555p-5, 0x1.5555555555555p-59}},
		[8]float64{1. / 720, 1. / 40320, 1. / 3628800, 1. / 479001600, 1. / 87178291200, 1. / 20922789888000, 1. / 6402373705728000, 1. / 2432902008176640000},
	}
)

// quick returns first * (1 + x*p(x)). It is much faster than [series]. The result ok is false if the error can change the
// last bit.
//
// Parameters:
//   - first: the first term.
//   - x: the variable, from -0.62 to 0.
//   - p: the coefficients.
func quick(first, x double, p *taylor) (result float64, ok bool) {
	rest := 0.
	for i := len(p.rest) - 1; i >= 0; i-- {
		rest = float64(rest*x.high) + p.rest[i]
	}
	// The rest changes the result by less than 2^-11, thus its rounding errors are less than 2^-61 of the result.
	sum := p.exact[1].add(twoProduct(rest, x.high))
	sum = p.exact[0].add(sum.mul(x))
	sum = double{1, 0}.add(sum.mul(x)).mul(first)
	limit := float64(math.Abs(sum.high) * 0x1p-60)
	return sum.high, sum.high+(sum.low+limit) == sum.high && sum.high+(sum.low-limit) == sum.high
}

// quadrant returns the sine of x + turns*pi/2.
//
// Parameters:
//   - x: the angle in radians. The accuracy decreases if it is larger than 1e9.
//   - turns: the number of quarter turns to add.
func quadrant(x float64, turns int) float64 {
	if math.IsNaN(x) || math.IsInf(x, 0) {
		return math.NaN()
	}
	n := math.RoundToEven(x / halfPi[0])
	r := reduce(x, n, halfPi)
	square := r.mul(r)
	square = double{-square.high, -square.low}
	turns += int(int64(n) & 3)
	first, p, divisor := r, &sineSeries, 2
	if turns&1 != 0 {
		first, p, divisor = double{1, 0}, &cosineSeries, 1
	}
	result, ok := quick(first, square, p)
	if !ok {
		result = series(first, square, divisor, 2).high
	}
	if turns&2 != 0 {
		return -result
	}
	return result
}

// Sin returns the sine of x.
//
// Parameters:
//   - x: the angle in radians.
func Sin(x float64) float64 {
	if x == 0 {
		return x // Keep the sign of zero.
	}
	return quadrant(x, 0)
}

// Cos returns the cosine of x.
//
// Parameters:
//   - x: the angle in radians.
func Cos(x float64) float64 { return quadrant(x, 1) }

// Exp returns e to the power x.
//
// Parameters:
//   - x: the exponent.
func Exp(x float64) float64 {
	if !(math.Abs(x) < 700) {
		return math.Exp(x) // The result is near a limit, or x is not a number.
	}
	n := math.RoundToEven(x / ln2[0])
	return math.Ldexp(series(double{1, 0}, reduce(x, n, ln2), 1, 1).high, int(n))
}

// Exp64To32 returns [Exp] as a float32. It is much faster than Exp.
//
// Parameters:
//   - x: the exponent.
func Exp64To32(x float64) float32 {
	v := math.Exp(x)
	return narrow(x, v, float64(v*0x1p-48), Exp)
}

// Cos64To32 returns [Cos] as a float32. It is much faster than Cos.
//
// Parameters:
//   - x: the angle in radians.
func Cos64To32(x float64) float32 { return narrow(x, math.Cos(x), 0x1p-46, Cos) }

// narrow rounds the result of a function to a float32. The package math can give different results on different computers. If
// the difference can change the rounding, narrow uses an accurate function.
//
// Parameters:
//   - x: the argument of the function.
//   - v: the result from the package math.
//   - tolerance: the largest possible error of v.
//   - accurate: the accurate function.
func narrow(x, v, tolerance float64, accurate func(float64) float64) float32 {
	if low := float32(v - tolerance); low == float32(v+tolerance) {
		return low
	}
	return float32(accurate(x))
}
