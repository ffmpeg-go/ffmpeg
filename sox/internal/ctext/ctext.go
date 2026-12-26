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

// Package ctext writes numbers in the same form as the function printf in C.
package ctext

import (
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
)

// number is a value with the format of C. It is different from the format of Go for %g, and for values that are not finite.
type number float64

// Format implements [fmt.Formatter].
//
// Parameters:
//   - state: the width and the precision.
//   - verb: the type of the format, such as 'f' or 'g'.
func (n number) Format(state fmt.State, verb rune) {
	precision, ok := state.Precision()
	if !ok {
		precision = 6
	}
	text := strconv.FormatFloat(float64(n), byte(verb), precision, 64)
	switch {
	case math.IsNaN(float64(n)):
		text = "-nan" // The result of 0/0 has this sign on x86.
	case math.IsInf(float64(n), 0):
		text = strings.ToLower(strings.TrimPrefix(text, "+"))
	}
	if width, ok := state.Width(); ok {
		text = strings.Repeat(" ", max(width-len(text), 0)) + text
	}
	io.WriteString(state, text)
}

// Printf writes text. The type of the numbers with a fraction must be float64.
//
// Parameters:
//   - w: the destination. Printf ignores its errors, thus use a buffer.
//   - format, args: refer to [fmt.Printf].
func Printf(w io.Writer, format string, args ...any) {
	for i, arg := range args {
		if value, ok := arg.(float64); ok {
			args[i] = number(value)
		}
	}
	fmt.Fprintf(w, format, args...)
}

// Decibels returns the level of a factor in decibels.
//
// Parameters:
//   - factor: the factor.
func Decibels(factor float64) float64 { return 20 * math.Log10(factor) }

// Compact returns a number with three digits and a letter for its size, such as "44.1k".
//
// Parameters:
//   - value: the number. It must not be negative.
func Compact(value float64) string {
	mantissa, exponentText, large := strings.Cut(fmt.Sprintf("%#.3g", value), "e+")
	whole, fraction, _ := strings.Cut(mantissa, ".")
	if !large {
		if strings.Trim(fraction, "0") != "" {
			return mantissa
		}
		return whole
	}
	exponent, _ := strconv.Atoi(exponentText)
	const letters = " kMGTPEZY"
	digits := whole + fraction
	if exponent >= 3*len(letters) {
		return mantissa + "e+" + exponentText
	}
	point := exponent%3 + 1
	if point < len(digits) {
		digits = digits[:point] + "." + digits[point:]
	}
	return digits + letters[exponent/3:][:1]
}
