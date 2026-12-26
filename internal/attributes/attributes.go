// Lists of names and values
// Copyright (c) 2000, 2001, 2002 Fabrice Bellard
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

// Ported to Go from libavformat/utils.c in FFmpeg 9.1.

// Package attributes reads the lists of names and values that network protocols and playlists contain.
package attributes

import "strings"

// Parse reads a list such as `realm="a", nonce="b"`. The names in the result have small letters.
//
// Parameters:
//   - text: the list.
func Parse(text string) map[string]string {
	values := map[string]string{}
	for {
		text = strings.TrimLeft(text, " ,\t")
		name, rest, found := strings.Cut(text, "=")
		if !found {
			return values
		}
		var value strings.Builder
		if quoted, isQuoted := strings.CutPrefix(rest, `"`); isQuoted {
			i := 0
			for ; i < len(quoted) && quoted[i] != '"'; i++ {
				if quoted[i] == '\\' && i+1 < len(quoted) {
					i++
				}
				value.WriteByte(quoted[i])
			}
			text = quoted[min(i+1, len(quoted)):]
		} else {
			end := strings.IndexAny(rest, ", ")
			if end < 0 {
				end = len(rest)
			}
			value.WriteString(rest[:end])
			text = rest[end:]
		}
		values[strings.ToLower(strings.TrimSpace(name))] = value.String()
	}
}
