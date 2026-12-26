// Copyright (c) 2006 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libavutil/softfloat.h in FFmpeg 9.1.

// Package softfloat calculates with floating-point numbers that consist of two integers. The results are the same on all
// computers.
package softfloat

// Number is a floating-point number with the value Mantissa * 2^(Exponent-30). The absolute value of the mantissa of a
// normal number is from 2^29 to 2^30-1.
type Number struct{ Mantissa, Exponent int32 }

const (
	lowestExponent = -149
	mantissaBits   = 29
)

// Zero is the number 0. One is the number 1.
var (
	Zero = Number{0, lowestExponent}
	One  = Number{1 << mantissaBits, 1}
)

// normalize makes the mantissa as large as possible.
func (a Number) normalize() Number {
	if a.Mantissa == 0 {
		return Zero
	}
	for uint32(a.Mantissa)+0x1FFFFFFF < 0x3FFFFFFF {
		a.Mantissa *= 2
		a.Exponent--
	}
	if a.Exponent < lowestExponent {
		return Zero
	}
	return a
}

// reduce makes a mantissa smaller that has one bit too many.
func (a Number) reduce() Number {
	if a.Mantissa+0x40000000 <= 0 {
		a.Exponent++
		a.Mantissa >>= 1
	}
	return a
}

// orZero returns zero if the number is too small.
func (a Number) orZero() Number {
	if a.Mantissa == 0 || a.Exponent < lowestExponent {
		return Zero
	}
	return a
}

// Mul returns the product a*b.
//
// Parameters:
//   - b: the second factor.
func (a Number) Mul(b Number) Number {
	mantissa := int32(int64(a.Mantissa) * int64(b.Mantissa) >> mantissaBits)
	return Number{mantissa, a.Exponent + b.Exponent - 1}.reduce().orZero()
}

// Div returns the quotient a/b.
//
// Parameters:
//   - b: the divisor. It must be a normal number and not zero.
func (a Number) Div(b Number) Number {
	quotient := int64(a.Mantissa) << (mantissaBits + 1) / int64(b.Mantissa)
	a.Exponent -= b.Exponent
	for int64(int32(quotient)) != quotient {
		quotient /= 2
		a.Exponent--
	}
	a.Mantissa = int32(quotient)
	return a.reduce().orZero()
}

// Add returns the sum a+b.
//
// Parameters:
//   - b: the second number.
func (a Number) Add(b Number) Number {
	distance := a.Exponent - b.Exponent
	switch {
	case distance < -31:
		return b
	case distance < 0:
		return Number{b.Mantissa + a.Mantissa>>-distance, b.Exponent}.reduce().normalize()
	case distance < 32:
		return Number{a.Mantissa + b.Mantissa>>distance, a.Exponent}.reduce().normalize()
	}
	return a
}

// Sub returns the difference a-b.
//
// Parameters:
//   - b: the second number.
func (a Number) Sub(b Number) Number { return a.Add(Number{-b.Mantissa, b.Exponent}) }

// Greater tells if a is larger than b.
//
// Parameters:
//   - b: the second number.
func (a Number) Greater(b Number) bool {
	distance := a.Exponent - b.Exponent
	switch {
	case distance < -31:
		return b.Mantissa < 0
	case distance < 0:
		return a.Mantissa>>-distance > b.Mantissa
	case distance < 32:
		return a.Mantissa > b.Mantissa>>distance
	}
	return a.Mantissa > 0
}

// FromFixed converts a fixed-point number.
//
// Parameters:
//   - v: the number.
//   - bits: the number of bits after the point in v.
func FromFixed(v int32, bits int) Number {
	exponent := int32(mantissaBits + 1 - bits)
	if v <= -1<<31+1 {
		exponent++
		v >>= 1
	}
	return Number{v, exponent}.reduce().normalize()
}

// Fixed converts the number to a fixed-point number. It rounds down.
//
// Parameters:
//   - bits: the number of bits after the point in the result.
func (a Number) Fixed(bits int) int32 {
	shift := int(a.Exponent) + bits - (mantissaBits + 1)
	if shift >= 0 {
		return a.Mantissa << shift
	}
	return a.Mantissa >> -shift
}
