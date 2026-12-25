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
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestRun examines a package that has a fused operation, a product with a conversion, and a call of math.FMA.
func TestRun(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	t.Setenv("GOWORK", "off")
	for name, text := range map[string]string{
		"go.mod": "module example\n\ngo 1.27\n",
		"a.go": `package example

import "math"

func Fused(a, b, c float64) float64 { return a*b + c }

func Rounded(a, b, c float64) float64 { return float64(a*b) + c }

func Explicit(a, b, c float64) float64 { return math.FMA(a, b, c) }
`} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var out strings.Builder
	if err := run([]string{"."}, &out); err == nil {
		t.Error("no error for a fused operation")
	}
	if got := out.String(); strings.Count(got, "\n") != 1 || !strings.Contains(got, "a.go:5: func Fused(") {
		t.Errorf("got %q", got)
	}
}
