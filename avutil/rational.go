// rational numbers
// Copyright (c) 2003 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libavutil/rational.c and libavutil/mathematics.c in FFmpeg 9.1.

package avutil

import (
	"cmp"
	"fmt"
	"math"
	"math/bits"
	"strconv"
	"strings"
)

// NoTimestamp is the value of a timestamp that is not known. It is AV_NOPTS_VALUE in FFmpeg.
const NoTimestamp = math.MinInt64

// Microseconds is the time base for times that a user gives. It is AV_TIME_BASE_Q in FFmpeg.
var Microseconds = Rational{1, 1000000}

// Rational is a fraction. A time base is a rational number of seconds.
type Rational struct{ Num, Den int }

// Inverse returns 1/r.
func (r Rational) Inverse() Rational { return Rational{r.Den, r.Num} }

// String returns the text "Num/Den".
func (r Rational) String() string { return fmt.Sprintf("%d/%d", r.Num, r.Den) }

// Rounding tells [Rescale] what to do with a fraction.
type Rounding int

const (
	RoundNearest  Rounding = iota // To the nearest integer. A half goes away from zero.
	RoundDown                     // Toward minus infinity.
	RoundUp                       // Toward plus infinity.
	RoundZero                     // Toward zero.
	RoundInfinity                 // Away from zero.
)

// Rescale returns a*b/c. The product can have 128 bits.
//
// Parameters:
//   - a: the value to change.
//   - b: the multiplier. It must not be negative.
//   - c: the divisor. It must be larger than zero.
//   - rounding: the method for a result that is not an integer.
//
// The result is [NoTimestamp] if it does not fit in 64 bits.
func Rescale(a, b, c int64, rounding Rounding) int64 {
	if c <= 0 || b < 0 {
		return NoTimestamp
	}
	if a < 0 {
		// The sign changes the direction of RoundDown and RoundUp.
		switch rounding {
		case RoundDown:
			rounding = RoundUp
		case RoundUp:
			rounding = RoundDown
		}
		return -Rescale(-max(a, -math.MaxInt64), b, c, rounding)
	}
	var add uint64
	switch rounding {
	case RoundNearest:
		add = uint64(c / 2)
	case RoundUp, RoundInfinity:
		add = uint64(c - 1)
	}
	high, low := bits.Mul64(uint64(a), uint64(b))
	low, carry := bits.Add64(low, add, 0)
	high += carry
	if high >= uint64(c) {
		return NoTimestamp
	}
	quotient, _ := bits.Div64(high, low, uint64(c))
	if quotient > math.MaxInt64 {
		return NoTimestamp
	}
	return int64(quotient)
}

// RescaleTime converts a timestamp to a different time base.
//
// Parameters:
//   - a: the timestamp. The function does not change [NoTimestamp].
//   - from: the time base of a.
//   - to: the time base of the result.
func RescaleTime(a int64, from, to Rational) int64 {
	if a == NoTimestamp {
		return a
	}
	return Rescale(a, int64(from.Num)*int64(to.Den), int64(from.Den)*int64(to.Num), RoundNearest)
}

// RescaleTimeRounded is [RescaleTime] with a different method for a result that is not an integer.
//
// Parameters:
//   - a: the timestamp. The function does not change [NoTimestamp] and the largest integer.
//   - from: the time base of a.
//   - to: the time base of the result.
//   - rounding: the method.
func RescaleTimeRounded(a int64, from, to Rational, rounding Rounding) int64 {
	if a == NoTimestamp || a == math.MaxInt64 {
		return a
	}
	return Rescale(a, int64(from.Num)*int64(to.Den), int64(from.Den)*int64(to.Num), rounding)
}

// AddTime adds a duration to a timestamp. Repeated additions do not collect the errors from the time base.
//
// Parameters:
//   - ts, base: the timestamp and its time base.
//   - duration: the duration in seconds. It must not be negative.
func AddTime(ts int64, base Rational, duration Rational) int64 {
	m, d := int64(duration.Num)*int64(base.Den), int64(duration.Den)*int64(base.Num)
	if d == 0 {
		return ts
	}
	if m%d == 0 && ts <= math.MaxInt64-m/d {
		return ts + m/d
	}
	if m < d {
		return ts
	}
	count := RescaleTime(ts, base, duration)
	start := RescaleTime(count, duration, base)
	if count == math.MaxInt64 || count == NoTimestamp || start == NoTimestamp {
		return ts
	}
	return AddSaturated(RescaleTime(count+1, duration, base), ts-start)
}

// AddSaturated returns a+b. If the sum does not fit in 64 bits, the result is the nearest limit.
//
// Parameters:
//   - a, b: the numbers.
func AddSaturated(a, b int64) int64 {
	sum := a + b
	if (a < 0) == (b < 0) && (sum < 0) != (a < 0) {
		if a < 0 {
			return math.MinInt64
		}
		return math.MaxInt64
	}
	return sum
}

// CompareTimes compares two timestamps that can have different time bases.
//
// Parameters:
//   - a, aBase: the first timestamp and its time base.
//   - b, bBase: the second timestamp and its time base.
//
// The result is negative if a is before b, zero if they are equal, and positive if a is after b.
func CompareTimes(a int64, aBase Rational, b int64, bBase Rational) int {
	return compareProducts(a, int64(aBase.Num)*int64(bBase.Den), b, int64(bBase.Num)*int64(aBase.Den))
}

// compareProducts compares a*b with c*d. The products can have 128 bits.
//
// Parameters:
//   - a, b, c, d: the factors. The factors b and d must be positive.
func compareProducts(a, b, c, d int64) int {
	if (a < 0) != (c < 0) || a == 0 || c == 0 {
		return cmp.Compare(a, c)
	}
	negative := a < 0
	if negative {
		a, c = -a, -c // This is also correct for the smallest number after the conversion to uint64.
	}
	high1, low1 := bits.Mul64(uint64(a), uint64(b))
	high2, low2 := bits.Mul64(uint64(c), uint64(d))
	result := cmp.Compare(high1, high2)
	if result == 0 {
		result = cmp.Compare(low1, low2)
	}
	if negative {
		return -result
	}
	return result
}

// ParseRational reads a positive fraction, such as "30000/1001", "16:9", "25" or "29.97".
//
// Parameters:
//   - s: the text.
func ParseRational(s string) (Rational, error) {
	bad := fmt.Errorf("%q is not a positive fraction", s)
	if num, den, isFraction := strings.Cut(strings.Replace(s, ":", "/", 1), "/"); isFraction {
		n, errNum := strconv.ParseInt(num, 10, 32)
		d, errDen := strconv.ParseInt(den, 10, 32)
		if errNum != nil || errDen != nil || n <= 0 || d <= 0 {
			return Rational{}, bad
		}
		divisor := GCD(n, d)
		return Rational{int(n / divisor), int(d / divisor)}, nil
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || !(v > 0) || v > math.MaxInt32 {
		return Rational{}, bad
	}
	// Continued fractions find the simplest fraction that is near the value.
	r := nearest(v, 1001000)
	if r.Num == 0 {
		return Rational{}, bad
	}
	return r, nil
}

// nearest returns a fraction near v.
//
// Parameters:
//   - v: a positive number.
//   - limit: the largest numerator and denominator, if v itself is not larger.
func nearest(v float64, limit float64) Rational {
	limit = max(limit, math.Floor(v))
	n0, d0, n1, d1 := 0.0, 1.0, 1.0, 0.0
	for x := v; ; {
		whole := math.Floor(x)
		n, d := float64(whole*n1)+n0, float64(whole*d1)+d0
		if n > limit || d > limit {
			break
		}
		n0, d0, n1, d1 = n1, d1, n, d
		if x-whole < 1e-9 {
			break
		}
		x = 1 / (x - whole)
	}
	return Rational{int(n1), int(d1)}
}

// Reduce returns the fraction num/den with small numbers.
//
// Parameters:
//   - num, den: the fraction.
//   - limit: the largest value for the numerator and the denominator.
//
// The result is exact if possible. If not, the result is the nearest fraction, and exact is false.
func Reduce(num, den, limit int64) (r Rational, exact bool) {
	if num < 0 || den < 0 {
		magnitude := func(v int64) int64 { return max(v, -max(v, -math.MaxInt64)) }
		r, exact = Reduce(magnitude(num), magnitude(den), limit)
		if num < 0 != (den < 0) { // Only the numerator of the result can be negative.
			r.Num = -r.Num
		}
		return r, exact
	}
	if divisor := GCD(num, den); divisor != 0 {
		num, den = num/divisor, den/divisor
	}
	if num <= limit && den <= limit {
		return Rational{int(num), int(den)}, true
	}
	// Find the terms of the continued fraction until the numbers are too large.
	n0, d0, n1, d1 := int64(0), int64(1), int64(1), int64(0)
	for den != 0 {
		x := num / den
		n, d := x*n1+n0, x*d1+d0
		if n > limit || d > limit {
			if n1 != 0 {
				x = (limit - n0) / n1
			}
			if d1 != 0 {
				x = min(x, (limit-d0)/d1)
			}
			if den*(2*x*d1+d0) > num*d1 {
				n1, d1 = x*n1+n0, x*d1+d0
			}
			break
		}
		n0, d0, n1, d1 = n1, d1, n, d
		num, den = den, num-den*x
	}
	return Rational{int(n1), int(d1)}, den == 0
}

// FromFloat returns the fraction that is the nearest to a number.
//
// Parameters:
//   - v: the number.
//   - limit: the largest value for the numerator and the denominator.
//
// The denominator is zero if the number is too large or not a number.
func FromFloat(v float64, limit int) Rational {
	switch {
	case math.IsNaN(v):
		return Rational{}
	case math.Abs(v) > math.MaxInt32+3:
		return Rational{int(math.Copysign(1, v)), 0}
	}
	_, exponent := math.Frexp(v)
	den := int64(1) << (62 - max(exponent-1, 0))
	num := int64(math.Floor(float64(v*float64(den)) + 0.5))
	negative := num < 0
	if negative {
		num = -num
	}
	r, _ := Reduce(num, den, int64(limit))
	if (r.Num == 0 || r.Den == 0) && v != 0 && limit > 0 && limit < math.MaxInt32 {
		r, _ = Reduce(num, den, math.MaxInt32)
	}
	if negative {
		r.Num = -r.Num
	}
	return r
}

// Float returns the value of the fraction.
func (r Rational) Float() float64 { return float64(r.Num) / float64(r.Den) }

// Mul returns the product of two fractions.
//
// Parameters:
//   - b: the other fraction.
func (r Rational) Mul(b Rational) Rational {
	product, _ := Reduce(int64(r.Num)*int64(b.Num), int64(r.Den)*int64(b.Den), math.MaxInt32)
	return product
}

// CompareDistance returns 1 if a is nearer to r than b, -1 if b is nearer, and 0 if the distances are equal.
//
// Parameters:
//   - a, b: the two values.
func (r Rational) CompareDistance(a, b Rational) int {
	// The middle between the two values is numerator/denominator.
	numerator := int64(a.Num)*int64(b.Den) + int64(b.Num)*int64(a.Den)
	denominator := 2 * int64(a.Den) * int64(b.Den)
	side := 0
	if Rescale(numerator, int64(r.Den), denominator, RoundUp) > int64(r.Num) {
		side++
	}
	if Rescale(numerator, int64(r.Den), denominator, RoundDown) < int64(r.Num) {
		side--
	}
	return side * b.Compare(a)
}

// Nearest returns the nearest value in a list. If the distances are equal, it returns the first one.
//
// Parameters:
//   - values: the list. It must not be empty.
func (r Rational) Nearest(values []Rational) Rational {
	nearest := values[0]
	for _, v := range values[1:] {
		if r.CompareDistance(v, nearest) > 0 {
			nearest = v
		}
	}
	return nearest
}

// Compare returns a negative number if r is less than b, zero if the values are equal, and a positive number if r is greater.
// The denominators must be positive.
//
// Parameters:
//   - b: the other number.
func (r Rational) Compare(b Rational) int {
	return cmp.Compare(int64(r.Num)*int64(b.Den), int64(b.Num)*int64(r.Den))
}

// GCD returns the greatest common divisor of two integers that are not negative.
//
// Parameters:
//   - a, b: the numbers.
func GCD(a, b int64) int64 {
	for b != 0 {
		a, b = b, a%b
	}
	return a
}

// DeltaRescaler converts the times of audio packets to a different time base. If the time base of the packets is not
// exact, it uses the numbers of samples to calculate more accurate times.
type DeltaRescaler struct {
	// Next is the time that the next packet has if there is no gap, in the unit of the samples. If it is
	// [NoTimestamp], the next result does not depend on the packets before it.
	Next int64
}

// Rescale converts the time of one packet.
//
// Parameters:
//   - ts, from: the time of the packet, and its time base.
//   - samples, unit: the length of the packet, and the time base for one sample.
//   - to: the time base of the result.
func (r *DeltaRescaler) Rescale(ts int64, from Rational, samples int64, unit, to Rational) int64 {
	exact := int64(from.Num)*int64(to.Den) <= int64(to.Num)*int64(from.Den)
	if r.Next != NoTimestamp && samples != 0 && !exact {
		// The correct time is between these limits, because the input is rounded.
		b, c := int64(from.Num)*int64(unit.Den), int64(from.Den)*int64(unit.Num)
		low, high := Rescale(2*ts-1, b, c, RoundDown)>>1, (Rescale(2*ts+1, b, c, RoundUp)+1)>>1
		if r.Next >= 2*low-high && r.Next <= 2*high-low {
			time := min(max(r.Next, low), high)
			r.Next = time + samples
			return RescaleTime(time, unit, to)
		}
	}
	r.Next = RescaleTime(ts, from, unit) + samples
	return RescaleTime(ts, from, to)
}
