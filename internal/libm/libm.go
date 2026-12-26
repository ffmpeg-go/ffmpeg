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
// The sine and the cosine are fast enough for each sample. The other functions are slow. Use them to make tables. For each sample,
// use [FastExp], [FastLog] and similar functions, or the functions for float32.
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

// quo returns x / y.
func (x double) quo(y double) double {
	first := float64(x.high / y.high)
	rest := x.add(y.mul(double{first, 0}).neg())
	return twoSum(first, float64(rest.high/y.high))
}

// neg returns -x.
func (x double) neg() double { return double{-x.high, -x.low} }

// These constants have three parts, so that a product with a large integer is still accurate.
var (
	halfPi = [3]float64{0x1.921fb54442d18p+0, 0x1.1a62633145c07p-54, -0x1.f1976b7ed8fbcp-110}
	ln2    = [3]float64{0x1.62e42fefa39efp-1, 0x1.abc9e3b39803fp-56, 0x1.7b57a079a1934p-111}
)

// inverseLn2 is 1/ln(2).
var inverseLn2 = double{1.4426950408889634, 2.0355273740931033e-17}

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
	sum := p.sum(x).mul(first)
	limit := float64(math.Abs(sum.high) * 0x1p-60)
	return sum.high, sum.high+(sum.low+limit) == sum.high && sum.high+(sum.low-limit) == sum.high
}

// sum returns 1 + x*p(x).
//
// Parameters:
//   - x: the variable, from -0.64 to 0.
func (p *taylor) sum(x double) double {
	rest := 0.
	for i := len(p.rest) - 1; i >= 0; i-- {
		rest = float64(rest*x.high) + p.rest[i]
	}
	// The rest changes the result by less than 2^-11, thus its rounding errors are less than 2^-61 of the result.
	sum := p.exact[1].add(twoProduct(rest, x.high))
	sum = p.exact[0].add(sum.mul(x))
	return double{1, 0}.add(sum.mul(x))
}

// phase is an angle that is prepared for one of the two series.
type phase struct {
	first, square double // The first term, and the negative square of the angle.
	p             *taylor
	divisor       int // The first divisor of [series].
	negative      bool
}

// quadrant prepares the calculation of the sine of x + turns*pi/2.
//
// Parameters:
//   - x: the angle in radians. It is a finite number. The accuracy decreases if it is larger than 1e9.
//   - turns: the number of quarter turns to add.
func quadrant(x float64, turns int) phase {
	n := math.RoundToEven(x / halfPi[0])
	r := reduce(x, n, halfPi)
	turns += int(int64(n) & 3)
	a := phase{r, r.mul(r).neg(), &sineSeries, 2, turns&2 != 0}
	if turns&1 != 0 {
		a.first, a.p, a.divisor = double{1, 0}, &cosineSeries, 1
	}
	return a
}

// exact returns the sine with the accuracy of two numbers.
func (a *phase) exact() double {
	result := series(a.first, a.square, a.divisor, 2)
	if a.negative {
		return result.neg()
	}
	return result
}

// turnedSine returns the sine of x + turns*pi/2. Refer to [quadrant] for the parameters.
func turnedSine(x float64, turns int) float64 {
	if math.IsNaN(x) || math.IsInf(x, 0) {
		return math.NaN()
	}
	if result, ok := tableSine(x, turns); ok {
		return result
	}
	a := quadrant(x, turns)
	result, ok := quick(a.first, a.square, a.p)
	if !ok {
		return a.exact().high
	}
	if a.negative {
		return -result
	}
	return result
}

// sineCosine returns the sine and the cosine of x with the accuracy of two numbers.
//
// Parameters:
//   - x: the angle in radians. It is a finite number.
func sineCosine(x float64) (sin, cos double) {
	a, b := quadrant(x, 0), quadrant(x, 1)
	return a.exact(), b.exact()
}

// Sin returns the sine of x.
//
// Parameters:
//   - x: the angle in radians.
func Sin(x float64) float64 {
	if x == 0 {
		return x // Keep the sign of zero.
	}
	return turnedSine(x, 0)
}

// Cos returns the cosine of x.
//
// Parameters:
//   - x: the angle in radians.
func Cos(x float64) float64 { return turnedSine(x, 1) }

// Tan returns the tangent of x.
//
// Parameters:
//   - x: the angle in radians.
func Tan(x float64) float64 {
	if x == 0 {
		return x // Keep the sign of zero.
	}
	if math.IsNaN(x) || math.IsInf(x, 0) {
		return math.NaN()
	}
	sin, cos := sineCosine(x)
	return sin.quo(cos).high
}

// Atan2 returns the angle of the point (x, y).
//
// Parameters:
//   - y, x: the coordinates of the point.
func Atan2(y, x float64) float64 {
	angle := math.Atan2(y, x)
	if y == 0 || x == 0 || math.IsNaN(angle) || math.IsInf(y, 0) || math.IsInf(x, 0) {
		return angle
	}
	// Turn the point back by the angle. The remaining angle is the error.
	sin, cos := sineCosine(angle)
	across := twoProductSum(y, cos, -x, sin)
	along := twoProductSum(x, cos, y, sin)
	return angle + across.quo(along).high
}

// Hypot returns the square root of x*x + y*y.
//
// Parameters:
//   - x, y: the lengths of two sides of a triangle with a right angle.
func Hypot(x, y float64) float64 {
	square := twoProduct(x, x).add(twoProduct(y, y))
	root := math.Sqrt(square.high)
	if root == 0 || math.IsInf(root, 0) || math.IsNaN(root) {
		return math.Hypot(x, y)
	}
	rest := square.add(twoProduct(-root, root))
	return root + rest.high/(2*root)
}

// twoProductSum returns a*b + c*d.
func twoProductSum(a float64, b double, c float64, d double) double {
	return b.mul(double{a, 0}).add(d.mul(double{c, 0}))
}

// exponential returns e to the power x as fraction * 2^exponent.
//
// Parameters:
//   - x: the exponent.
func exponential(x float64) (fraction double, exponent int) {
	n := math.RoundToEven(x / ln2[0])
	return series(double{1, 0}, reduce(x, n, ln2), 1, 1), int(n)
}

// Exp returns e to the power x.
//
// Parameters:
//   - x: the exponent.
func Exp(x float64) float64 {
	if !(math.Abs(x) < 700) {
		return math.Exp(x) // The result is near a limit, or x is not a number.
	}
	fraction, exponent := exponential(x)
	return math.Ldexp(fraction.high, exponent)
}

// Exp2 returns 2 to the power x.
//
// Parameters:
//   - x: the exponent.
func Exp2(x float64) float64 {
	if !(math.Abs(x) < 1000) {
		return math.Exp2(x) // The result is near a limit, or x is not a number.
	}
	n := math.RoundToEven(x)
	power := double{ln2[0], ln2[1]}.mul(double{x - n, 0})
	return math.Ldexp(series(double{1, 0}, power, 1, 1).high, int(n))
}

// Exp10 returns 10 to the power x. The result is the same as from the function ff_exp10 of FFmpeg, which rounds the
// logarithm first.
//
// Parameters:
//   - x: the exponent.
func Exp10(x float64) float64 { return Exp2(float64(math.Ln10 / math.Ln2 * x)) }

// Exp1032 is the function ff_exp10f of FFmpeg, which returns 10**x in single precision.
//
// Parameters:
//   - x: the exponent.
func Exp1032(x float32) float32 { return Exp232(float32(math.Ln10 / math.Ln2 * float64(x))) }

// Sinh returns the hyperbolic sine of x.
//
// Parameters:
//   - x: the argument.
func Sinh(x float64) float64 {
	if x == 0 || !(math.Abs(x) < 300) {
		return math.Sinh(x)
	}
	// The sum of the odd terms is accurate also for small numbers. A large number needs more terms.
	variable := double{x, 0}
	return series(variable, variable.mul(variable), 2, 2).high
}

// Cosh returns the hyperbolic cosine of x.
//
// Parameters:
//   - x: the argument, from -300 to 300.
func Cosh(x float64) float64 { return series(double{1, 0}, twoProduct(x, x), 1, 2).high }

// Log returns the natural logarithm of x.
//
// Parameters:
//   - x: the argument.
func Log(x float64) float64 { return logarithmOf(x).high }

// Log10 returns the logarithm of x to the base 10. The method is the same as in the C library of GNU, thus the last bit is
// also the same.
//
// Parameters:
//   - x: the argument.
func Log10(x float64) float64 {
	if !(x >= 0x1p-1022 && x <= math.MaxFloat64) {
		return math.Log10(x)
	}
	fraction, exponent := math.Frexp(x) // The fraction is from 0.5 to 1.
	if exponent > 0 {
		fraction, exponent = fraction*2, exponent-1
	}
	const high, low = 0x1.34413509f6p-2, 0x1.9fef311f12b36p-42 // The logarithm of 2.
	return float64(float64(exponent)*low) + float64(math.Log10E*FastLog(fraction)) + float64(float64(exponent)*high)
}

// Pow returns x to the power y. The number x must be positive.
//
// Parameters:
//   - x: the base.
//   - y: the exponent.
func Pow(x, y float64) float64 {
	power := logarithmOf(x).mul(double{y, 0})
	if !(x > 0 && math.Abs(power.high) < 700) {
		return math.Pow(x, y)
	}
	n := math.RoundToEven(power.high / ln2[0])
	rest := reduce(power.high, n, ln2).add(double{power.low, 0})
	return math.Ldexp(series(double{1, 0}, rest, 1, 1).high, int(n))
}

// Pow64To32 returns [Pow] as a float32. It is much faster than Pow.
//
// Parameters:
//   - x: the base.
//   - y: the exponent.
func Pow64To32(x, y float64) float32 {
	v := math.Pow(x, y)
	return narrow(x, v, float64(v*0x1p-46), func(x float64) float64 { return Pow(x, y) })
}

// Log2 returns the logarithm of x to the base 2.
//
// Parameters:
//   - x: the argument.
func Log2(x float64) float64 {
	fraction, exponent := math.Frexp(x)
	if fraction == 0.5 || !(x > 0 && x <= math.MaxFloat64) {
		return math.Log2(x)
	}
	part := logarithmOf(fraction).mul(inverseLn2)
	return double{float64(exponent), 0}.add(part).high
}

// logarithmOf returns the natural logarithm of x.
//
// Parameters:
//   - x: the argument.
func logarithmOf(x float64) double {
	estimate := math.Log(x)
	if x == 1 || math.IsNaN(estimate) || math.IsInf(estimate, 0) {
		return double{estimate, 0}
	}
	// This is one step of the method of Newton. Its error is approximately the square of the error of the estimate.
	power, exponent := exponential(-estimate)
	fraction, own := math.Frexp(x)
	ratio := power.mul(double{math.Ldexp(fraction, own+exponent), 0})
	return double{estimate, 0}.add(ratio.add(double{-1, 0}))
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
