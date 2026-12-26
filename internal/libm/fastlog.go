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

// logSteps is the number of parts between 1 and 2 in the table for [FastLog].
const logSteps = 128

// logPart has the data for the numbers near a multiple of 1/logSteps.
type logPart struct {
	inverse   float64 // The approximate inverse of the number.
	high, low float64 // The logarithm of 1/inverse. The last bits of the high part are zero.
}

// logFirst is the index of the first number in the table.
const logFirst = logSteps*181/256 - 1

// logParts has the numbers from 0.7 to 1.42.
var logParts = func() (table [logSteps*3/4 + 1]logPart) {
	for i := range table {
		inverse := logSteps / float64(i+logFirst)
		value := logarithmOf(inverse).neg()
		high := math.Float64frombits(math.Float64bits(value.high) &^ (1<<16 - 1))
		table[i] = logPart{inverse, high, value.high - high + value.low}
	}
	return table
}()

// FastLog returns the natural logarithm of x. The error is less than 0.52 units in the last place, thus the result is almost
// always the same as from [Log] and from the GNU C Library. It is fast enough for each sample.
//
// Parameters:
//   - x: the argument.
func FastLog(x float64) float64 {
	const smallest = 0x1p-1022
	if !(x >= smallest && x <= math.MaxFloat64) {
		return math.Log(x)
	}
	y := fastLogarithm(x)
	return y.high + y.low
}

// FastLog2 is a version of [FastLog] for the base 2.
//
// Parameters:
//   - x: the argument.
func FastLog2(x float64) float64 {
	const smallest = 0x1p-1022
	if !(x >= smallest && x <= math.MaxFloat64) {
		return math.Log2(x)
	}
	return fastLogarithm(x).mul(inverseLn2).high
}

// FastPow returns x to the power y. It is accurate if the logarithm of the result is not much larger than 10. It is fast enough
// for each sample.
//
// Parameters:
//   - x: the base. It is not negative.
//   - y: the exponent.
func FastPow(x, y float64) float64 {
	const smallest = 0x1p-1022
	if !(x >= smallest && x <= math.MaxFloat64) {
		return math.Pow(x, y)
	}
	power := fastLogarithm(x).mul(double{y, 0})
	if !(math.Abs(power.high) < 700) {
		return math.Pow(x, y)
	}
	return fastExponential(power)
}

// fastLogarithm returns the natural logarithm of a positive number. The low part is not always smaller than the last bit of the
// high part.
//
// Parameters:
//   - x: the argument.
func fastLogarithm(x float64) double {
	const half = 0x3fe6a09e667f3bcd // The bits of the square root of 1/2.
	// x = 2^k * m. The number m is between the square roots of 1/2 and 2.
	bits := math.Float64bits(x)
	k := (int64(bits) - half) >> 52
	m := math.Float64frombits(bits - uint64(k)<<52)

	part := &logParts[int(float64(m*logSteps)+0.5)-logFirst]
	product := twoProduct(m, part.inverse)
	r := product.high - 1
	base := float64(float64(k)*0x1.62e42fefa0000p-1) + part.high // This sum is exact.
	low := float64(float64(k)*0x1.cf79abc9e3b39p-40) + part.low + float64(product.low*(1-r))

	// The remaining part is the Taylor series of log(1 + r) without its first term.
	square := float64(r * r)
	rest := float64(square * (-0.5 + float64(r*(1./3)) +
		float64(square*(-0.25+float64(r*(1./5))+float64(square*(-1./6+float64(r*(1./7))))))))
	sum := base + r
	return double{sum, base - sum + r + (low + rest)}
}
