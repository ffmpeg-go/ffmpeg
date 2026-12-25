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

package eval

import (
	_ "embed"
	"fmt"
	"math"
	"strings"
	"testing"
)

//go:embed testdata/fate-eval.txt
var fateResults string

// TestFATE compares the results with the test fate-eval of FFmpeg. Each line has the form 'EXPRESSION' -> VALUE.
func TestFATE(t *testing.T) {
	for line := range strings.Lines(fateResults) {
		text, want, _ := strings.Cut(strings.TrimSpace(line), "' -> ")
		v, err := Calculate(text[1:], nil, nil)
		got := fmt.Sprintf("%f", v)
		if math.IsNaN(v) {
			got = "nan"
		}
		if got != want || (err != nil) != (want == "nan") {
			t.Errorf("%s: got %s and error %v, want %s", text[1:], got, err, want)
		}
	}
}

// TestProgram checks the constants and functions of a program.
func TestProgram(t *testing.T) {
	double := Function{"double", 1, func(context any, a, _ float64) float64 { return 2*a + context.(float64) }}
	e, err := Parse("double(in_w) - n^2", []string{"n", "in_w"}, double)
	if err != nil {
		t.Fatal(err)
	}
	if got := e.EvalWith([]float64{3, 20}, 0.5); got != 31.5 {
		t.Errorf("got %g, want 31.5", got)
	}
}

// TestParseNumber checks numbers with units.
func TestParseNumber(t *testing.T) {
	for _, c := range []struct {
		text string
		want float64
		rest string
	}{
		{"1.5k,", 1500, ","}, {"2MiB", 16 << 20, ""}, {"0x1f:", 31, ":"}, {"1e3", 1000, ""}, {"-20dB", 0.1, ""},
		{"-inf", math.Inf(-1), ""}, {".5", 0.5, ""}, {"-", 0, "-"}, {"x", 0, "x"}, {"3e", 3, "e"},
	} {
		if got, rest := ParseNumber(c.text); got != c.want || rest != c.rest {
			t.Errorf("ParseNumber(%q) = %g, %q; want %g, %q", c.text, got, rest, c.want, c.rest)
		}
	}
}

// FuzzParse checks that bad expressions give an error and do not stop the program.
func FuzzParse(f *testing.F) {
	for line := range strings.Lines(fateResults) {
		f.Add(line)
	}
	f.Fuzz(func(t *testing.T, text string) {
		if _, err := Parse(text, []string{"x"}); err != nil && text == "x" {
			t.Fatal(err)
		}
	})
}

// BenchmarkEval measures one calculation of a usual expression.
func BenchmarkEval(b *testing.B) {
	e, err := Parse("if(gt(in_w, 640), (in_w-640)/2, mod(n, 10)*4)", []string{"in_w", "n"})
	if err != nil {
		b.Fatal(err)
	}
	values := []float64{1920, 7}
	for b.Loop() {
		e.Eval(values)
	}
}
