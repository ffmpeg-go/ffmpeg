// Names of the files of a DASH stream
// Copyright (c) 2017 Samsung Electronics, Co., Ltd.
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

// Ported to Go from libavformat/dash.c in FFmpeg 9.1.

package dash

import (
	"strconv"
	"strings"
)

// fields has the values for the identifiers in a template.
type fields struct {
	representation string // The value of $RepresentationID$.
	number         int64  // The value of $Number$.
	bandwidth      int64  // The value of $Bandwidth$ in bits per second.
	time           int64  // The value of $Time$ in the time base of the stream.
}

// fill makes the name of a file from a template, such as "chunk-$RepresentationID$-$Number%05d$.m4s".
//
// Parameters:
//   - template: the template. The function keeps the text of an unknown identifier.
//   - values: the values.
func fill(template string, values *fields) string {
	var name strings.Builder
	for {
		before, rest, found := strings.Cut(template, "$")
		name.WriteString(before)
		if !found {
			return name.String()
		}
		identifier, after, closed := strings.Cut(rest, "$")
		value, known := values.expand(identifier)
		if !closed || !known {
			name.WriteByte('$')
			template = rest
			continue
		}
		name.WriteString(value)
		template = after
	}
}

// expand returns the text for one identifier. The second result is false if the identifier is not known.
//
// Parameters:
//   - identifier: the text between the two characters "$", such as "Number%05d". It is empty for the character "$" itself.
func (f *fields) expand(identifier string) (string, bool) {
	switch identifier {
	case "":
		return "$", true
	case "RepresentationID":
		return f.representation, true
	}
	name, format, formatted := strings.Cut(identifier, "%")
	var value int64
	switch name {
	case "Number":
		value = f.number
	case "Bandwidth":
		value = f.bandwidth
	case "Time":
		value = f.time
	default:
		return "", false
	}
	text := strconv.FormatInt(value, 10)
	if !formatted {
		return text, true
	}
	// The only permitted format is a width of one digit, such as "%05d".
	if len(format) != 3 || format[0] != '0' || format[1] < '0' || format[1] > '9' || format[2] != 'd' {
		return "", false
	}
	sign := ""
	if value < 0 {
		sign, text = "-", text[1:]
	}
	return sign + strings.Repeat("0", max(int(format[1]-'0')-len(sign)-len(text), 0)) + text, true
}
