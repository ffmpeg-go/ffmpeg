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

package image2

import (
	"path/filepath"
	"slices"
	"strings"
)

// expand returns the names of the files that agree with a pattern of the shell. If there is no such file, the result is the
// pattern.
//
// Parameters:
//   - pattern: the pattern. It can contain "*", "?", "[a-z]" and "{one,two}".
func expand(pattern string) []string {
	var names []string
	for _, p := range expandBraces(pattern) {
		// The shell uses "!" to exclude characters, and the library of Go uses "^".
		found, err := filepath.Glob(strings.ReplaceAll(p, "[!", "[^"))
		if err != nil {
			continue
		}
		found = slices.DeleteFunc(found, func(name string) bool { return isHidden(p, name) })
		slices.Sort(found)
		names = append(names, found...)
	}
	if len(names) == 0 {
		return []string{pattern}
	}
	return names
}

// isHidden tells if a part of a name starts with a period, but the pattern does not. The wildcards ignore such files.
//
// Parameters:
//   - pattern: the pattern.
//   - name: a name that agrees with the pattern.
func isHidden(pattern, name string) bool {
	patterns, parts := strings.Split(filepath.Clean(pattern), "/"), strings.Split(filepath.Clean(name), "/")
	for i, part := range parts {
		if strings.HasPrefix(part, ".") && i < len(patterns) && !strings.HasPrefix(patterns[i], ".") {
			return true
		}
	}
	return false
}

// expandBraces returns one pattern for each selection of the parts between braces.
//
// Parameters:
//   - pattern: the pattern.
func expandBraces(pattern string) []string {
	start := strings.IndexByte(pattern, '{')
	if start < 0 || strings.HasPrefix(pattern[start:], "{}") {
		return []string{pattern}
	}
	var all []string
	depth, from := 0, start+1
	var parts []string
	for i := start; i < len(pattern); i++ {
		switch c := pattern[i]; {
		case c == '{':
			depth++
		case c == ',' && depth == 1:
			parts = append(parts, pattern[from:i])
			from = i + 1
		case c == '}':
			if depth--; depth > 0 {
				continue
			}
			for _, part := range append(parts, pattern[from:i]) {
				all = append(all, expandBraces(pattern[:start]+part+pattern[i+1:])...)
			}
			return all
		}
	}
	return []string{pattern} // There is no closing brace.
}
