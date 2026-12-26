// Text for dates in the format of the C library
// Copyright (c) 2026 The ffmpeg-go authors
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

// Package strftime makes the text for a date from a pattern of the C library, such as "%Y-%m-%d".
package strftime

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// layouts gives the layout of the Go library for each conversion that has an equivalent.
var layouts = map[byte]string{
	'A': "Monday", 'a': "Mon", 'B': "January", 'b': "Jan", 'h': "Jan", 'c': "Mon Jan _2 15:04:05 2006", 'D': "01/02/06",
	'd': "02", 'e': "_2", 'F': "2006-01-02", 'H': "15", 'I': "03", 'M': "04", 'm': "01", 'p': "PM", 'P': "pm", 'R': "15:04",
	'r': "03:04:05 PM", 'S': "05", 'T': "15:04:05", 'X': "15:04:05", 'x': "01/02/06", 'Y': "2006", 'y': "06", 'Z': "MST",
	'z': "-0700", 'j': "002",
}

// Format makes the text for a date.
//
// Parameters:
//   - pattern: the pattern. A percent sign starts a conversion. A number after the sign is the smallest width. The function
//     copies the conversions that it does not know.
//   - t: the date.
func Format(pattern string, t time.Time) string {
	var out strings.Builder
	for i := 0; i < len(pattern); i++ {
		if pattern[i] != '%' {
			out.WriteByte(pattern[i])
			continue
		}
		start := i
		for i++; i < len(pattern) && pattern[i] >= '0' && pattern[i] <= '9'; i++ {
		}
		if i == len(pattern) {
			out.WriteString(pattern[start:])
			break
		}
		text, known := convert(pattern[i], t)
		if !known {
			text = pattern[start : i+1]
		} else if width, _ := strconv.Atoi(pattern[start+1 : i]); width > len(text) {
			fill := "0"
			if text != "" && (text[0] < '0' || text[0] > '9') {
				fill = " "
			}
			text = strings.Repeat(fill, min(width, 1000)-len(text)) + text
		}
		out.WriteString(text)
	}
	return out.String()
}

// convert makes the text for one conversion. The second result is false if the function does not know it.
//
// Parameters:
//   - letter: the letter of the conversion.
//   - t: the date.
func convert(letter byte, t time.Time) (string, bool) {
	if layout, simple := layouts[letter]; simple {
		return t.Format(layout), true
	}
	weekday, day := int(t.Weekday()), t.YearDay()-1
	year, week := t.ISOWeek()
	switch letter {
	case '%':
		return "%", true
	case 'n':
		return "\n", true
	case 't':
		return "\t", true
	case 'C':
		return fmt.Sprintf("%02d", t.Year()/100), true
	case 'G':
		return strconv.Itoa(year), true
	case 'g':
		return fmt.Sprintf("%02d", year%100), true
	case 'V':
		return fmt.Sprintf("%02d", week), true
	case 'k':
		return fmt.Sprintf("%2d", t.Hour()), true
	case 'l':
		return fmt.Sprintf("%2d", (t.Hour()+11)%12+1), true
	case 's':
		return strconv.FormatInt(t.Unix(), 10), true
	case 'u':
		return strconv.Itoa((weekday+6)%7 + 1), true
	case 'w':
		return strconv.Itoa(weekday), true
	case 'U': // The first Sunday starts week 1.
		return fmt.Sprintf("%02d", (day+7-weekday)/7), true
	case 'W': // The first Monday starts week 1.
		return fmt.Sprintf("%02d", (day+7-(weekday+6)%7)/7), true
	}
	return "", false
}
