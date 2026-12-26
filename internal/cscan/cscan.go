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

// Package cscan reads numbers and words from text with the rules of the C function sscanf. Many subtitle formats have no exact
// definition, thus the port must accept the same text as the C code. The functions of the package fmt have different rules
// for spaces and for widths.
package cscan

import (
	"math"
	"strconv"
	"strings"
)

// Scan reads values from text.
//
// Parameters:
//   - text: the text. It ends at the first zero byte.
//   - format: the format of the text. It can have the conversions %d, %u, %x, %f, %c, %[...] and %n, with a width and with the
//     character "*", which ignores the value. A space agrees with all white space, also if there is none.
//   - values: the variables. The type is *int for numbers with 32 bits, *int64 for numbers with 64 bits, *float32 or
//     *float64 for %f, *byte for %c and *string for %[...].
//
// The result is the number of values that the function read. As in C, %n does not count, and it has no value if the text does
// not agree with the format before it.
func Scan(text, format string, values ...any) (count int) {
	rest := text
	for i := 0; i < len(format); i++ {
		switch c := format[i]; {
		case isSpace(c):
			rest = trimSpace(rest)
			continue
		case c != '%':
			if rest == "" || rest[0] != c {
				return count
			}
			rest = rest[1:]
			continue
		}
		i++
		ignored := format[i] == '*'
		if ignored {
			i++
		}
		width := 0
		for ; format[i] >= '0' && format[i] <= '9'; i++ {
			width = width*10 + int(format[i]-'0')
		}
		kind := format[i]
		var set string
		if kind == '[' {
			size := strings.IndexByte(format[i+2:], ']') + 2 // The first character of a set can be a bracket.
			set = format[i+1 : i+size]
			i += size
		}
		var value any
		if !ignored {
			value, values = values[0], values[1:]
		}
		if kind == 'n' {
			*value.(*int) = len(text) - len(rest)
			continue
		}
		if width == 0 {
			width = math.MaxInt
		}
		if kind != 'c' && kind != '[' {
			rest = trimSpace(rest)
		}
		size := convert(rest[:min(width, len(rest))], kind, set, value)
		if size == 0 {
			return count
		}
		rest = rest[size:]
		if !ignored {
			count++
		}
	}
	return count
}

// convert reads one value and returns the number of bytes in it, or zero if the text is not correct.
//
// Parameters:
//   - text: the text that the value can use.
//   - kind: the letter of the conversion.
//   - set: the permitted characters for a set. A first character "^" selects all other characters.
//   - value: the variable, or nil.
func convert(text string, kind byte, set string, value any) (size int) {
	switch kind {
	case 'd', 'u', 'x':
		base := int64(10)
		if kind == 'x' {
			base = 16
		}
		number, size := Integer(text, base)
		if v, ok := value.(*int); ok && size > 0 {
			if *v = int(int32(number)); kind != 'd' {
				*v = int(uint32(number))
			}
		} else if v, ok := value.(*int64); ok && size > 0 {
			*v = number
		}
		return size
	case 'f':
		size, complete := decimalSize(text)
		if !complete || size == 0 {
			return 0
		}
		switch v := value.(type) { // The errors tell only that the number is too large.
		case *float32:
			number, _ := strconv.ParseFloat(text[:size], 32)
			*v = float32(number)
		case *float64:
			*v, _ = strconv.ParseFloat(text[:size], 64)
		}
		return size
	case 'c':
		if text == "" || text[0] == 0 {
			return 0
		}
		if v, ok := value.(*byte); ok {
			*v = text[0]
		}
		return 1
	case '[':
		wanted := true
		if rest, opposite := strings.CutPrefix(set, "^"); opposite {
			set, wanted = rest, false
		}
		for size < len(text) && text[size] != 0 && inSet(text[size], set) == wanted {
			size++
		}
		if v, ok := value.(*string); ok && size > 0 {
			*v = text[:size]
		}
		return size
	}
	panic("cscan: conversion " + string(rune(kind)))
}

// inSet tells if a set of characters has a character.
//
// Parameters:
//   - c: the character.
//   - set: the characters. A range has the form "0-9".
func inSet(c byte, set string) bool {
	for i := 0; i < len(set); i++ {
		if i+2 < len(set) && set[i+1] == '-' {
			if c >= set[i] && c <= set[i+2] {
				return true
			}
			i += 2
		} else if c == set[i] {
			return true
		}
	}
	return false
}

// Integer reads an integer as the C function strtol. A number that is too large becomes the largest number with 64 bits.
//
// Parameters:
//   - text: the text. It must not start with a space.
//   - base: the base of the number, 10 or 16.
//
// The second result is the number of bytes, or zero if the text does not start with a number.
func Integer(text string, base int64) (value int64, size int) {
	negative := false
	i := 0
	if i < len(text) && (text[i] == '-' || text[i] == '+') {
		negative = text[i] == '-'
		i++
	}
	if base == 16 && i+2 < len(text) && text[i] == '0' && text[i+1]|0x20 == 'x' && digit(text[i+2]) < 16 {
		i += 2
	}
	first, limited := i, false
	for ; i < len(text) && digit(text[i]) < base; i++ {
		d := digit(text[i])
		if limited = limited || value > (math.MaxInt64-d)/base; !limited {
			value = value*base + d
		}
	}
	if i == first {
		return 0, 0
	}
	switch {
	case limited && negative:
		value = math.MinInt64
	case limited:
		value = math.MaxInt64
	case negative:
		value = -value
	}
	return value, i
}

// digit returns the value of a digit. The result is larger than all bases if the character is not a digit.
//
// Parameters:
//   - c: the character.
func digit(c byte) int64 {
	switch {
	case c >= '0' && c <= '9':
		return int64(c - '0')
	case c|0x20 >= 'a' && c|0x20 <= 'z':
		return int64(c|0x20-'a') + 10
	}
	return math.MaxInt8
}

// decimalSize returns the number of bytes of a number with a decimal point at the start of text. It is zero if there is no
// number.
//
// Parameters:
//   - text: the text.
//
// The result complete is false if the number has an exponent without digits. The size does not include such an exponent.
func decimalSize(text string) (size int, complete bool) {
	i, digits := 0, 0
	if i < len(text) && (text[i] == '-' || text[i] == '+') {
		i++
	}
	// skip goes to the character after the next digits.
	skip := func() (count int) {
		for ; i < len(text) && digit(text[i]) < 10; i++ {
			count++
		}
		return count
	}
	digits = skip()
	if i < len(text) && text[i] == '.' {
		i++
		digits += skip()
	}
	if digits == 0 {
		return 0, true
	}
	size = i
	if i < len(text) && text[i]|0x20 == 'e' {
		i++
		if i < len(text) && (text[i] == '-' || text[i] == '+') {
			i++
		}
		if skip() == 0 {
			return size, false
		}
	}
	return i, true
}

// isSpace tells if a character is white space.
//
// Parameters:
//   - c: the character.
func isSpace(c byte) bool { return c == ' ' || c >= '\t' && c <= '\r' }

// trimSpace removes the white space at the start of text.
//
// Parameters:
//   - text: the text.
func trimSpace(text string) string {
	for text != "" && isSpace(text[0]) {
		text = text[1:]
	}
	return text
}

// Number reads the integer at the start of text, as the C function atoi. The result is zero if there is no integer.
//
// Parameters:
//   - text: the text.
func Number(text string) int {
	value, _ := Integer(trimSpace(text), 10)
	return int(int32(value))
}

// Float reads the number at the start of text, as the C function atof. The result is zero if there is no number.
//
// Parameters:
//   - text: the text.
func Float(text string) float64 {
	value, _ := Decimal(text)
	return value
}

// Cut returns the integer at the start of text and the text after it, as the C function strtol.
//
// Parameters:
//   - text: the text.
//
// The result found is false if there is no integer. Then the rest is the full text.
func Cut(text string) (value int64, rest string, found bool) {
	trimmed := trimSpace(text)
	value, size := Integer(trimmed, 10)
	if size == 0 {
		return 0, text, false
	}
	return value, trimmed[size:], true
}

// Decimal returns the number with a decimal point at the start of text, as the C function strtod.
//
// Parameters:
//   - text: the text.
//
// The result found is false if there is no number.
func Decimal(text string) (value float64, found bool) {
	text = trimSpace(text)
	size, _ := decimalSize(text)
	value, _ = strconv.ParseFloat(text[:size], 64) // A number that is too large becomes infinity.
	return value, size > 0
}
