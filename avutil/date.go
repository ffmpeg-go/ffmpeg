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

// clockFields gives the layout of Go for the fields of the function strftime in the C locale.
var clockFields = map[byte]string{
	'a': "Mon", 'A': "Monday", 'b': "Jan", 'h': "Jan", 'B': "January", 'c': "Mon Jan _2 15:04:05 2006", 'd': "02", 'D': "01/02/06",
	'e': "_2", 'F': "2006-01-02", 'H': "15", 'I': "03", 'j': "002", 'm': "01", 'M': "04", 'p': "PM", 'P': "pm", 'r': "03:04:05 PM",
	'R': "15:04", 'S': "05", 'T': "15:04:05", 'x': "01/02/06", 'X': "15:04:05", 'y': "06", 'Y': "2006", 'z': "-0700", 'Z': "MST",
}

// FormatClock writes a time with the fields of the C function strftime in the C locale.
//
// Parameters:
//   - format: the text with the fields, such as "%Y-%m-%d". The function keeps a field that it does not know.
//   - t: the time.
func FormatClock(format string, t time.Time) string {
	var out strings.Builder
	year, week := t.ISOWeek()
	for i := 0; i < len(format); i++ {
		if format[i] != '%' || i+1 == len(format) {
			out.WriteByte(format[i])
			continue
		}
		i++
		if layout := clockFields[format[i]]; layout != "" {
			out.WriteString(t.Format(layout))
			continue
		}
		weekday := int(t.Weekday()) // Zero for Sunday.
		switch format[i] {
		case '%':
			out.WriteByte('%')
		case 'n':
			out.WriteByte('\n')
		case 't':
			out.WriteByte('\t')
		case 'C':
			fmt.Fprintf(&out, "%02d", t.Year()/100)
		case 'g':
			fmt.Fprintf(&out, "%02d", year%100)
		case 'G':
			fmt.Fprint(&out, year)
		case 'k':
			fmt.Fprintf(&out, "%2d", t.Hour())
		case 'l':
			fmt.Fprintf(&out, "%2d", (t.Hour()+11)%12+1)
		case 's':
			fmt.Fprint(&out, t.Unix())
		case 'u':
			fmt.Fprint(&out, (weekday+6)%7+1)
		case 'U':
			fmt.Fprintf(&out, "%02d", (t.YearDay()-1+7-weekday)/7)
		case 'V':
			fmt.Fprintf(&out, "%02d", week)
		case 'w':
			fmt.Fprint(&out, weekday)
		case 'W':
			fmt.Fprintf(&out, "%02d", (t.YearDay()-1+7-(weekday+6)%7)/7)
		default:
			out.WriteString(format[i-1 : i+1])
		}
	}
	return out.String()
}
