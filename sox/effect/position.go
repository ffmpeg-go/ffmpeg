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

// Ported to Go from src/effects_i.c in sox_ng 14.9.0.1.

package effect

import (
	"fmt"
	"strconv"
	"strings"
)

// timeLetters has the characters that a time or a number of samples can contain.
const timeLetters = "0123456789:.ets"

// maxSamples is the maximum number of samples in a part of a length. It prevents an overflow in the calculations.
const maxSamples = 1 << 56

// ParseSamples reads a length and returns the number of samples for one channel, and the text after the length.
//
// A length is a time, such as "1:30.5", or a number of samples, such as "4000s". It can have several parts with "+" or
// "-" between them.
//
// Parameters:
//   - text: the text.
//   - rate: the sample rate.
func ParseSamples(text string, rate float64) (samples int64, rest string, err error) {
	return parseSum(text, rate, 0, '+', 't')
}

// ParseCount is the same as [ParseSamples], but a number without a unit is a number of samples.
//
// Parameters: refer to ParseSamples.
func ParseCount(text string, rate float64) (samples int64, rest string, err error) {
	return parseSum(text, rate, 0, '+', 's')
}

// parseSum adds the parts of a length to a number of samples. A negative sum becomes zero.
//
// Parameters:
//   - text: the text.
//   - rate: the sample rate.
//   - sum: the number of samples at the start.
//   - sign: the sign of the first part.
//   - unit: the unit of a number that has none, 't' for seconds or 's' for samples.
func parseSum(text string, rate float64, sum int64, sign, unit byte) (samples int64, rest string, err error) {
	for {
		text = strings.TrimLeft(text, " ")
		size := len(text) - len(strings.TrimLeft(text, timeLetters))
		part, err := parsePart(text[:size], rate, unit)
		if err != nil {
			return 0, text, err
		}
		if sign == '-' {
			part = -part
		}
		sum = min(max(sum+part, 0), maxSamples)
		if text = text[size:]; text == "" || text[0] != '+' && text[0] != '-' {
			return sum, text, nil
		}
		sign, text = text[0], text[1:]
	}
}

// parsePart reads one part of a length. The part must contain nothing else.
//
// Parameters:
//   - text: the part.
//   - rate: the sample rate.
//   - unit: refer to [parseSum].
func parsePart(text string, rate float64, unit byte) (int64, error) {
	bad := fmt.Errorf("the length %q is not correct", text)
	hasExponent := strings.Contains(text, "e")
	isTime := strings.HasSuffix(text, "t") || strings.Contains(text, ":") || strings.Contains(text, ".") && !hasExponent ||
		unit == 't' && !strings.HasSuffix(text, "s")
	if !isTime || hasExponent {
		value, rest, ok := ScanNumber(strings.TrimSuffix(text, "s"))
		if !ok || isTime || rest != "" || value > maxSamples {
			return 0, bad
		}
		return int64(value + .5), nil
	}

	text = strings.TrimSuffix(text, "t")
	clock, fraction, hasFraction := strings.Cut(text, ".")
	fields := strings.Split(clock, ":")
	if len(fields) > 3 || clock == "" && !hasFraction || clock != "" && fields[0] == "" {
		return 0, bad
	}
	var samples int64
	for i, field := range fields {
		if i > 0 {
			samples *= 60
		}
		if field == "" {
			continue // SoX permits "1:" for one minute.
		}
		value, err := strconv.ParseInt(field, 10, 64)
		if err != nil {
			return 0, bad
		}
		sum := float64(samples) + float64(rate*float64(value))
		if sum > maxSamples {
			return 0, bad
		}
		samples = int64(sum)
	}
	if hasFraction {
		value, err := strconv.ParseFloat("."+fraction, 64)
		if err != nil {
			return 0, bad
		}
		samples = int64(float64(samples) + float64(rate*value) + .5)
	}
	return samples, nil
}

// Position is a point in a sound, as in the arguments of the effect "trim". The first character gives its origin: "=" for
// the start of the sound, "+" for the position before this one, and "-" for the end.
type Position struct {
	text   string
	origin byte
}

// ParsePosition examines the text of a position and returns the text after it.
//
// Parameters:
//   - text: the text.
//   - origin: the origin if the text does not contain one.
func ParsePosition(text string, origin byte) (Position, string, error) {
	if text != "" && strings.IndexByte("+-=", text[0]) >= 0 {
		origin, text = text[0], text[1:]
	}
	p := Position{text, origin}
	length, _ := p.sign()
	_, rest, err := parseSum(length, 0, 0, '+', 't')
	p.text = text[:len(text)-len(rest)]
	return p, rest, err
}

// ParsePositions reads a list of positions. Each argument must contain only one.
//
// Parameters:
//   - args: the arguments.
//   - origin: the origin of the positions that do not contain one.
func ParsePositions(args []string, origin byte) ([]Position, error) {
	list := make([]Position, len(args))
	for i, text := range args {
		p, rest, err := ParsePosition(text, origin)
		if err != nil || rest != "" {
			return nil, fmt.Errorf("the position %q is not correct", text)
		}
		list[i] = p
	}
	return list, nil
}

// sign returns the text without its sign, and the sign of the first part.
func (p Position) sign() (length string, sign byte) {
	sign = '+'
	if p.origin == '=' {
		return p.text, sign
	}
	sign = p.origin
	if p.text != "" && (p.text[0] == '+' || p.text[0] == '-') {
		return p.text[1:], p.text[0]
	}
	return p.text, sign
}

// Resolve returns the number of samples from the start of the sound to the position. If the length of the sound is not
// known, only the position "-0" can be relative to the end, and the result is [UnknownLength].
//
// Parameters:
//   - signal: the sound.
//   - latest: the result for the position before this one.
func (p Position) Resolve(signal *Signal, latest int64) (int64, error) {
	var start int64
	switch p.origin {
	case '+':
		start = latest
	case '-':
		if start = signal.Frames(); start == UnknownLength {
			if p.text == "0" {
				return UnknownLength, nil
			}
			return 0, fmt.Errorf("the position \"-%s\" needs the length of the sound, which is not known", p.text)
		}
	}
	length, sign := p.sign()
	position, _, err := parseSum(length, signal.Rate, start, sign, 't')
	return position, err
}
