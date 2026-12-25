// Dates in options and metadata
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

// Ported to Go from libavutil/parseutils.c in FFmpeg 9.1.

package avutil

import (
	"fmt"
	"strings"
	"time"
)

// dateFields contains the numbers of a date in the order year, month, day, hour, minute and second.
type dateFields [6]int

// dateField is a number in the text of a date.
type dateField struct {
	index           int // The position in [dateFields].
	lowest, highest int
	digits          int // The largest number of digits.
}

// dateCodes contains the fields for the letters in a format.
var dateCodes = map[byte]dateField{
	'Y': {0, 0, 9999, 4}, 'm': {1, 1, 12, 2}, 'd': {2, 1, 31, 2}, 'H': {3, 0, 23, 2}, 'M': {4, 0, 59, 2}, 'S': {5, 0, 59, 2},
}

const dateSpaces = " \t\n\v\f\r"

// scan reads the first fields in a text. It returns the remaining text.
//
// Parameters:
//   - text: the text.
//   - format: the letters of [dateCodes], and the signs between them. A space agrees with any number of spaces.
func (f *dateFields) scan(text, format string) (rest string, ok bool) {
	for i := range len(format) {
		field, isField := dateCodes[format[i]]
		switch {
		case isField:
			value, n := 0, 0
			for ; n < field.digits && n < len(text) && text[n] >= '0' && text[n] <= '9'; n++ {
				value = 10*value + int(text[n]-'0')
			}
			if n == 0 || value < field.lowest || value > field.highest {
				return "", false
			}
			f[field.index], text = value, text[n:]
		case format[i] == ' ':
			text = strings.TrimLeft(text, dateSpaces)
		case text == "" || text[0] != format[i]:
			return "", false
		default:
			text = text[1:]
		}
	}
	return text, true
}

// scanAny is the same as scan, but it uses the first format that is correct.
//
// Parameters:
//   - text: the text.
//   - formats: the formats.
func (f *dateFields) scanAny(text string, formats ...string) (rest string, ok bool) {
	for _, format := range formats {
		if rest, ok = f.scan(text, format); ok {
			return rest, true
		}
	}
	return "", false
}

// ParseDate reads a date and a time, such as "2026-12-25T10:20:30.5Z", "20261225 102030+01:00" or "now". Without a time zone,
// the time is local. Without a date, the function uses the present day.
//
// Parameters:
//   - text: the text.
func ParseDate(text string) (time.Time, error) {
	now := time.Now()
	if strings.EqualFold(text, "now") {
		return now, nil
	}
	invalid := fmt.Errorf("invalid date %q: %w", text, ErrInvalidData)
	var f dateFields
	rest, hasDate := f.scanAny(text, "Y - m - d", "Ymd")
	if !hasDate {
		rest = text
	}
	if rest != "" && (rest[0] == 'T' || rest[0] == 't') {
		rest = rest[1:]
	} else {
		rest = strings.TrimLeft(rest, dateSpaces)
	}
	rest, ok := f.scanAny(rest, "H:M:S", "HMS")
	if !ok {
		return time.Time{}, invalid
	}
	micros := 0
	if strings.HasPrefix(rest, ".") {
		rest = rest[1:]
		for unit := 100000; len(rest) > 0 && rest[0] >= '0' && rest[0] <= '9'; unit /= 10 {
			micros += unit * int(rest[0]-'0')
			rest = rest[1:]
		}
	}
	zone := time.Local
	if strings.HasPrefix(rest, "Z") || strings.HasPrefix(rest, "z") {
		zone, rest = time.UTC, rest[1:]
	} else if hasDate && rest != "" && (rest[0] == '+' || rest[0] == '-') {
		var shift dateFields
		sign := rest[0]
		if rest, ok = shift.scanAny(rest[1:], "H:M", "HM", "H"); !ok {
			return time.Time{}, invalid
		}
		seconds := 60 * (60*shift[3] + shift[4])
		if sign == '-' {
			seconds = -seconds
		}
		zone = time.FixedZone("", seconds)
	}
	if rest != "" {
		return time.Time{}, invalid
	}
	if !hasDate {
		year, month, day := now.In(zone).Date()
		f[0], f[1], f[2] = year, int(month), day
	}
	return time.Date(f[0], time.Month(f[1]), f[2], f[3], f[4], f[5], 1000*micros, zone), nil
}

// FormatDate returns a date as FFmpeg writes it in metadata.
//
// Parameters:
//   - t: the date.
func FormatDate(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000000Z") }
