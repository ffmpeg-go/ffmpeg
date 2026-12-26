// Internal interface of SoX for effects
// Copyright (c) 2005-2012 Chris Bagwell and SoX contributors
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

// Ported to Go from src/effects_i.c, src/util.c and src/sox_i.h in sox_ng 14.9.0.1.

package effect

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

// ScanNumber reads a finite number at the start of a text. It returns the number and the text after it. The result ok is
// false if there is no number.
//
// Parameters:
//   - text: the text.
func ScanNumber(text string) (value float64, rest string, ok bool) {
	text = strings.TrimLeft(text, " \t\n")
	end := scanDigits(text, 0)
	if end < 0 {
		return 0, text, false
	}
	if end < len(text) && (text[end] == 'e' || text[end] == 'E') {
		exponent := end + 1
		if exponent < len(text) && (text[exponent] == '+' || text[exponent] == '-') {
			exponent++
		}
		start := exponent
		for exponent < len(text) && isDigit(text[exponent]) {
			exponent++
		}
		if exponent > start {
			end = exponent
		}
	}
	value, err := strconv.ParseFloat(text[:end], 64)
	if err != nil && math.IsInf(value, 0) {
		return 0, text, false
	}
	return value, text[end:], true
}

// scanDigits returns the position after a sign, digits and a decimal point, or -1 if there are no digits.
//
// Parameters:
//   - text: the text.
//   - at: the position of the start.
func scanDigits(text string, at int) int {
	if at < len(text) && (text[at] == '+' || text[at] == '-') {
		at++
	}
	digits, point := 0, false
	for ; at < len(text); at++ {
		if isDigit(text[at]) {
			digits++
		} else if text[at] == '.' && !point {
			point = true
		} else {
			break
		}
	}
	if digits == 0 {
		return -1
	}
	return at
}

// isDigit tells if a character is a decimal digit.
//
// Parameters:
//   - c: the character.
func isDigit(c byte) bool { return '0' <= c && c <= '9' }

// ParseNumber reads a text that contains only a finite number.
//
// Parameters:
//   - what: the name of the number, for the error.
//   - text: the text.
func ParseNumber(what, text string) (float64, error) {
	value, rest, ok := ScanNumber(text)
	if !ok || strings.TrimSpace(rest) != "" {
		return 0, fmt.Errorf("the %s %q is not a number", what, text)
	}
	return value, nil
}

// Arguments reads optional arguments in their order. The first error stops it.
type Arguments struct {
	List []string // The arguments that remain.
	err  error
}

// Number returns the next argument if it starts with a number, or the usual value.
//
// Parameters:
//   - name: the name of the argument, for the error.
//   - usual: the usual value.
//   - low, high: the limits.
func (a *Arguments) Number(name string, usual, low, high float64) float64 {
	if a.err != nil || len(a.List) == 0 {
		return usual
	}
	value, rest, ok := ScanNumber(a.List[0])
	if !ok {
		return usual
	}
	switch {
	case rest != "":
		a.err = fmt.Errorf("the %s %q is not a number", name, a.List[0])
	case value < low || value > high:
		a.err = fmt.Errorf("the %s %q must be from %g to %g", name, a.List[0], low, high)
	}
	a.List = a.List[1:]
	return value
}

// Flag returns true and removes the next argument if it is equal to the name.
//
// Parameters:
//   - name: the option, such as "-m".
func (a *Arguments) Flag(name string) bool {
	if len(a.List) == 0 || a.List[0] != name {
		return false
	}
	a.List = a.List[1:]
	return true
}

// Finish returns the first error, or [ErrUsage] if arguments remain.
func (a *Arguments) Finish() error {
	if a.err == nil && len(a.List) > 0 {
		return ErrUsage
	}
	return a.err
}

// FindName returns the number of the name that starts with a text. It ignores the case. The result is -1 if there is no
// such name, or more than one.
//
// Parameters:
//   - text: the full name or its first letters.
//   - names: all names.
func FindName(text string, names ...string) int {
	found := -1
	for i, name := range names {
		if strings.EqualFold(name, text) {
			return i
		}
		if len(text) <= len(name) && strings.EqualFold(name[:len(text)], text) {
			if found >= 0 {
				return -1
			}
			found = i
		}
	}
	return found
}

// semitones has the distances of the notes A to G from the note A above the middle C.
var semitones = [...]int{0, 2, -9, -7, -5, -4, -2}

// ParseFrequency reads a frequency in hertz and returns the text after it. It can end with "k" for kilohertz. The text can
// also be a note, such as "C#5", or "%" with the number of semitones above 440 Hz.
//
// Parameters:
//   - text: the text.
func ParseFrequency(text string) (frequency float64, rest string, err error) {
	bad := fmt.Errorf("the frequency %q is not correct", text)
	if relative, ok := strings.CutPrefix(text, "%"); ok {
		note, rest, ok := ScanNumber(relative)
		if !ok {
			return 0, text, bad
		}
		return 440 * math.Pow(2, note/12), rest, nil
	}
	if text != "" && 'A' <= text[0] && text[0] <= 'G' {
		note, rest := semitones[text[0]-'A'], text[1:]
		if after, ok := strings.CutPrefix(rest, "b"); ok {
			note, rest = note-1, after
		} else if after, ok := strings.CutPrefix(rest, "#"); ok {
			note, rest = note+1, after
		}
		if rest != "" && isDigit(rest[0]) {
			note, rest = note+12*(int(rest[0])-'4'), rest[1:]
		}
		return 440 * math.Pow(2, float64(note)/12), rest, nil
	}
	frequency, rest, ok := ScanNumber(text)
	if !ok || frequency < 0 {
		return 0, text, bad
	}
	if after, ok := strings.CutPrefix(rest, "k"); ok {
		frequency, rest = frequency*1000, after
	}
	return frequency, rest, nil
}
