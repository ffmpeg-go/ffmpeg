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

import (
	"math"

	"github.com/avsuite-go/ffmpeg/internal/libm"
)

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

// Sqrt returns the square root of a number. The number must not be negative.
func (a Number) Sqrt() Number {
	if a.Mantissa == 0 {
		return Zero
	}
	// The table contains the roots of the mantissas. The function interpolates between two entries.
	i, rest := (a.Mantissa-1<<mantissaBits)>>20, int64(a.Mantissa&0xFFFFF)
	root := (int64(squareRoots[i])*(1<<20-rest) + int64(squareRoots[i+1])*rest + 1<<19) >> 20
	if a.Exponent&1 != 0 {
		root = (root*int64(squareRoots[0]) + 1<<28) >> 29
	}
	if root < 1<<30 {
		a.Exponent -= 2
	} else {
		root >>= 1
	}
	return Number{int32(root), a.Exponent>>1 + 1}
}

// SinCos returns the sine and the cosine of an angle with 30 bits after the point.
//
// Parameters:
//   - angle: the angle in units of pi*2^-30.
func SinCos(angle int32) (sin, cos int32) {
	// The function adds the angles for four groups of bits.
	cos, sin = cosineTable(angle>>26), cosineTable(angle>>26-8)
	for i, shift := range [3]int{21, 16, 11} {
		t, j := &smallAngles[i], angle>>shift&31
		s, c := int64(t[j][0]), int64(t[j][1])
		if shift == 11 {
			rest := int64(angle & 0x7FF)
			s = (s*(0x800-rest) + int64(t[j+1][0])*rest + 0x400) >> 11
			c = (c*(0x800-rest) + int64(t[j+1][1])*rest + 0x400) >> 11
		}
		sin, cos = int32((int64(cos)*s+int64(sin)*c+1<<29)>>30), int32((int64(cos)*c-int64(sin)*s+1<<29)>>30)
	}
	return sin, cos
}

// cosineTable returns the cosine of i*pi/16.
//
// Parameters:
//   - i: the number of the angle.
func cosineTable(i int32) int32 {
	v := largeAngles[i&15]
	if i&16 != 0 {
		return -v
	}
	return v
}

// largeAngles contains the cosines of the angles from 0 to 15*pi/16. The negative values are too large by one, as in FFmpeg.
var largeAngles = func() (table [16]int32) {
	for i := range table {
		table[i] = fromFloat(libm.Cos(float64(i) * math.Pi / 16))
		if i > 8 {
			table[i]++
		}
	}
	return table
}()

// smallAngles contains the sines and the cosines of multiples of pi/2^9, pi/2^14 and pi/2^19.
var smallAngles = func() (tables [3][33][2]int32) {
	for i := range tables {
		for j := range tables[i] {
			angle := math.Ldexp(float64(j)*math.Pi, -9-5*i)
			tables[i][j] = [2]int32{fromFloat(libm.Sin(angle)), fromFloat(libm.Cos(angle))}
		}
	}
	return tables
}()

// fromFloat converts a number to a fixed-point number with 30 bits after the point.
//
// Parameters:
//   - v: the number.
func fromFloat(v float64) int32 { return int32(math.RoundToEven(v * (1 << 30))) }
