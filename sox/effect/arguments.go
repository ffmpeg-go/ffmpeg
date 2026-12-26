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
	"io"
	"math"
	"os"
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
	List    []string // The arguments that remain.
	letters string   // The options that remain in an argument such as "-abc".
	err     error
}

// Option returns the next option, such as "-a", and its value. The letter is 0 if the next argument is not an option, or
// after an error. One argument can have more than one option. The value can be in the same argument as the option.
//
// Parameters:
//   - letters: the options that are possible. A colon after a letter shows that the option has a value.
func (a *Arguments) Option(letters string) (letter byte, value string) {
	if a.err != nil {
		return 0, ""
	}
	if a.letters == "" {
		if len(a.List) == 0 || len(a.List[0]) < 2 || a.List[0][0] != '-' {
			return 0, ""
		}
		a.letters = a.List[0][1:]
		a.List = a.List[1:]
		if a.letters == "-" {
			a.letters = ""
			return 0, ""
		}
	}
	letter, a.letters = a.letters[0], a.letters[1:]
	i := strings.IndexByte(letters, letter)
	if letter == ':' || i < 0 {
		a.err = fmt.Errorf("%w: the option -%c does not exist", ErrUsage, letter)
		return 0, ""
	}
	if i+1 == len(letters) || letters[i+1] != ':' {
		return letter, ""
	}
	value, a.letters = a.letters, ""
	if value == "" {
		if len(a.List) == 0 {
			a.err = fmt.Errorf("%w: the option -%c needs a value", ErrUsage, letter)
			return 0, ""
		}
		value, a.List = a.List[0], a.List[1:]
	}
	return letter, value
}

// Limited reads a number. An error stops the subsequent calls of the other methods.
//
// Parameters:
//   - name: the name of the number, for the error.
//   - text: the text.
//   - low, high: the limits.
func (a *Arguments) Limited(name, text string, low, high float64) float64 {
	value, err := ParseNumber(name, text)
	if err == nil && (value < low || value > high) {
		err = fmt.Errorf("the %s %q must be from %g to %g", name, text, low, high)
	}
	if a.err == nil {
		a.err = err
	}
	return value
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
	text := a.List[0]
	if _, _, ok := ScanNumber(text); !ok {
		return usual
	}
	a.List = a.List[1:]
	return a.Limited(name, text, low, high)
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

// Err returns the first error.
func (a *Arguments) Err() error { return a.err }

// Finish returns the first error, or [ErrUsage] if arguments remain.
func (a *Arguments) Finish() error {
	if a.err == nil && len(a.List) > 0 {
		return ErrUsage
	}
	return a.err
}

// OpenText opens a text file that is an argument of an effect. The name "-" is the standard input.
//
// Parameters:
//   - name: the name of the file.
func OpenText(name string) (io.ReadCloser, error) {
	if name == "-" {
		return io.NopCloser(os.Stdin), nil
	}
	return os.Open(name)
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

// ParseNote reads a note, such as "C#5", and returns its distance from the note A4 in semitones, and the text after it.
// The result ok is false if there is no note.
//
// Parameters:
//   - text: the text.
func ParseNote(text string) (note int, rest string, ok bool) {
	if text == "" || text[0] < 'A' || text[0] > 'G' {
		return 0, text, false
	}
	note, rest = semitones[text[0]-'A'], text[1:]
	if after, ok := strings.CutPrefix(rest, "b"); ok {
		note, rest = note-1, after
	} else if after, ok := strings.CutPrefix(rest, "#"); ok {
		note, rest = note+1, after
	}
	if rest != "" && isDigit(rest[0]) {
		note, rest = note+12*(int(rest[0])-'4'), rest[1:]
	}
	return note, rest, true
}

// EqualTuning returns the frequency of a note if all semitones have the same ratio.
//
// Parameters:
//   - note: the distance from the note A4 in semitones.
func EqualTuning(note float64) float64 { return 440 * math.Pow(2, note/12) }

// ParseFrequency reads a frequency in hertz and returns the text after it. It can end with "k" for kilohertz. The text can
// also be a note, such as "C#5", or "%" with the number of semitones above 440 Hz.
//
// Parameters:
//   - text: the text.
func ParseFrequency(text string) (frequency float64, rest string, err error) {
	return ParseTunedFrequency(text, EqualTuning)
}

// ParseTunedFrequency is the same as [ParseFrequency], but with a different function for the notes.
//
// Parameters:
//   - text: the text.
//   - tuning: refer to [EqualTuning].
func ParseTunedFrequency(text string, tuning func(note float64) float64) (frequency float64, rest string, err error) {
	bad := fmt.Errorf("the frequency %q is not correct", text)
	if relative, ok := strings.CutPrefix(text, "%"); ok {
		note, rest, ok := ScanNumber(relative)
		if !ok {
			return 0, text, bad
		}
		return tuning(note), rest, nil
	}
	if note, rest, ok := ParseNote(text); ok {
		return tuning(float64(note)), rest, nil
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
