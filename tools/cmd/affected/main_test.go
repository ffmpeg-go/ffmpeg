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

package main

import (
	"slices"
	"testing"
)

// TestAffected checks which packages are selected for each type of change.
func TestAffected(t *testing.T) {
	// "top" imports "mid", "mid" imports "low", and only the tests of "other" import "mid".
	packages := []goPackage{
		{Dir: "/r/low", ImportPath: "low"},
		{Dir: "/r/mid", ImportPath: "mid", Imports: []string{"low"}},
		{Dir: "/r/top", ImportPath: "top", Imports: []string{"mid"}},
		{Dir: "/r/other", ImportPath: "other", XTestImports: []string{"mid"}},
		{Dir: "/r/gpl/eq", ImportPath: "eq"},
	}
	for i := range packages {
		packages[i].Module.Dir = "/r"
	}
	packages[4].Module.Dir = "/r/gpl"

	for file, want := range map[string][]string{
		"low/a.go":          {"low", "mid", "top", "other"},
		"low/a_test.go":     {"low"},
		"low/testdata/x":    {"low"},
		"low/README.md":     nil,
		"other/a.go":        {"other"},
		"top/table.csv":     {"top"},
		"gpl/go.mod":        {"eq"},
		"go.work":           {"low", "mid", "top", "other", "eq"},
		".github/ci.yml":    nil,
		"removed/remove.go": nil,
	} {
		var got []string
		for _, p := range affected(packages, "/r", []string{file}) {
			got = append(got, p.ImportPath)
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: got %v, want %v", file, got, want)
		}
	}
}
