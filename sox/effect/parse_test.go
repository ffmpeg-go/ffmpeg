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

package effect

import (
	"math"
	"strings"
	"testing"
)

// TestParseSamples has the cases from the test program in src/effects_i.c of sox_ng.
func TestParseSamples(t *testing.T) {
	for _, c := range []struct {
		text    string
		samples int64
		size    int // The number of characters in the length.
	}{
		{"0", 0, 1}, {"1", 10000, 1}, {"0s", 0, 2}, {"0s,", 0, 2}, {"0s@", 0, 2}, {"0t", 0, 2}, {"0t/", 0, 2},
		{"1s", 1, 2}, {"1s,", 1, 2}, {" 01s", 1, 4}, {"1e6s", 1000000, 4}, {"1t", 10000, 2}, {"1t@", 10000, 2},
		{"1.1t", 11000, 4}, {"1.1t,", 11000, 4}, {".0", 0, 2}, {"0.0", 0, 3}, {"0:0.0", 0, 5}, {"0:0:0.0", 0, 7},
		{".1", 1000, 2}, {".10", 1000, 3}, {"0.1", 1000, 3}, {"1.1", 11000, 3}, {"1:1.1", 611000, 5},
		{"1:1:1.1", 36611000, 7}, {"1:1", 610000, 3}, {"1:01", 610000, 4}, {"1:1:1", 36610000, 5}, {"1:", 600000, 2},
		{"1::", 36000000, 3}, {"0.444444", 4444, 8}, {"0.555555", 5556, 8}, {"1:23+37", 1200000, 7},
		{"12t+12s", 120012, 7}, {"1e6s-10", 900000, 7}, {"10-2:00", 0, 7}, {"123-45+12s+2:00-3e3s@foo", 1977012, 20},
	} {
		samples, rest, err := ParseSamples(c.text, 10000)
		if err != nil || samples != c.samples || len(c.text)-len(rest) != c.size {
			t.Errorf("%q: got %d samples from %d characters (%v), want %d from %d", c.text, samples, len(c.text)-len(rest), err,
				c.samples, c.size)
		}
	}
	for _, text := range []string{"1e6t", "x", "", "1:2:3:4", "::1", ".", "1e99s", "9000000000000000000", "9999999999:0:0"} {
		if samples, _, err := ParseSamples(text, 10000); err == nil {
			t.Errorf("%q: got %d samples, want an error", text, samples)
		}
	}
}

// TestParseCount checks the numbers without a unit.
func TestParseCount(t *testing.T) {
	for text, want := range map[string]int64{"7": 7, "7s": 7, "7t": 70000, "1:0": 600000, ".5": 5000, "1e3": 1000, "1.5e3+2": 1502} {
		if got, rest, err := ParseCount(text, 10000); err != nil || got != want || rest != "" {
			t.Errorf("%q: got %d (%v), want %d", text, got, err, want)
		}
	}
}

// TestPosition checks the origins of positions.
func TestPosition(t *testing.T) {
	known := &Signal{Rate: 100, Channels: 2, Length: 2000}
	for _, c := range []struct {
		text string
		want int64
	}{{"1", 200}, {"=1", 100}, {"+1", 200}, {"+-.5", 50}, {"-1", 900}, {"-0", 1000}, {"-+1", 1100}, {"=1+5s", 105}, {"-20", 0}} {
		p, rest, err := ParsePosition(c.text+",x", '+')
		if err != nil || rest != ",x" {
			t.Errorf("%q: the rest is %q (%v)", c.text, rest, err)
			continue
		}
		if got, err := p.Resolve(known, 100); err != nil || got != c.want {
			t.Errorf("%q: got %d (%v), want %d", c.text, got, err, c.want)
		}
	}
	unknown := &Signal{Rate: 100, Channels: 2, Length: UnknownLength}
	list, err := ParsePositions([]string{"-0", "-1"}, '=')
	if err != nil {
		t.Fatal(err)
	}
	if got, err := list[0].Resolve(unknown, 0); err != nil || got != UnknownLength {
		t.Errorf("-0 with an unknown length: got %d (%v)", got, err)
	}
	if got, err := list[1].Resolve(unknown, 0); err == nil {
		t.Errorf("-1 with an unknown length: got %d, want an error", got)
	}
	if _, err := ParsePositions([]string{"1@"}, '='); err == nil {
		t.Error("a position with text after it must give an error")
	}
}

// TestParseFrequency checks notes and numbers.
func TestParseFrequency(t *testing.T) {
	for _, c := range []struct {
		text, rest string
		want       float64
	}{{"100", "", 100}, {"1.5k,", ",", 1500}, {"A4", "", 440}, {"A5", "", 880}, {"C4", "", 261.6255653}, {"Bb3x", "x", 233.0818808},
		{"F#4", "", 369.9944227}, {"%12", "", 880}, {"1e2", "", 100}, {"1ex", "ex", 1}} {
		got, rest, err := ParseFrequency(c.text)
		if err != nil || rest != c.rest || math.Abs(got-c.want) > 1e-6 {
			t.Errorf("%q: got %v and %q (%v), want %v and %q", c.text, got, rest, err, c.want, c.rest)
		}
	}
	for _, text := range []string{"", "-5", "x", "%", "1e999"} {
		if got, _, err := ParseFrequency(text); err == nil {
			t.Errorf("%q: got %v, want an error", text, got)
		}
	}
}

// TestArguments checks optional arguments and names.
func TestArguments(t *testing.T) {
	a := Arguments{List: []string{"-x", "3"}}
	if !a.Flag("-x") || a.Flag("-y") || a.Number("a", 1, 0, 5) != 3 || a.Number("b", 7, 0, 9) != 7 || a.Finish() != nil {
		t.Errorf("the arguments are not correct: %+v", a)
	}
	for _, text := range []string{"6", "-1", "3x", "x"} {
		a := Arguments{List: []string{text}}
		if a.Number("a", 1, 0, 5); a.Finish() == nil {
			t.Errorf("%q: want an error", text)
		}
	}
	for text, want := range map[string]int{"TANH": 0, "s": -1, "sq": 1, "si": 2, "sqrtx": -1} {
		if got := FindName(text, "tanh", "sqrt", "sin"); got != want {
			t.Errorf("FindName(%q) = %d, want %d", text, got, want)
		}
	}
}

// TestConversions checks the samples at the limits.
func TestConversions(t *testing.T) {
	var clips int64
	for _, c := range []struct {
		got, want int32
		clips     int64
	}{
		{Round(1.5, &clips), 2, 0}, {Round(-1.5, &clips), -2, 0},
		{Round(MaxSample+.4, &clips), MaxSample, 0}, {FromFloat(1, &clips), MaxSample, 0},
		{FromFloat(-1, &clips), MinSample, 0}, {Truncate(-1.9, &clips), -1, 0},
	} {
		if c.got != c.want {
			t.Errorf("got %d, want %d", c.got, c.want)
		}
	}
	if clips != 0 {
		t.Errorf("%d samples clipped, want 0", clips)
	}
	Round(MaxSample+1, &clips)
	Round(MinSample-1, &clips)
	Truncate(3e9, &clips)
	Truncate(-3e9, &clips)
	FromFloat(1.1, &clips)
	FromFloat32(-1.1, &clips)
	if ToFloat32(MaxSample, &clips); clips != 7 {
		t.Errorf("%d samples clipped, want 7", clips)
	}
}

// FuzzParse looks for texts that cause a failure.
func FuzzParse(f *testing.F) {
	for _, text := range []string{"1:23+37", "C#5", "%-3.5e1k", "-1e6s", "+-:.1t"} {
		f.Add(text)
	}
	f.Fuzz(func(t *testing.T, text string) {
		if _, rest, err := ParseFrequency(text); err == nil && !strings.HasSuffix(text, rest) {
			t.Errorf("the rest %q is not the end of %q", rest, text)
		}
		p, rest, err := ParsePosition(text, '=')
		if err != nil {
			return
		}
		if !strings.HasSuffix(text, rest) {
			t.Errorf("the rest %q is not the end of %q", rest, text)
		}
		if got, err := p.Resolve(&Signal{Rate: 1000, Channels: 1, Length: 1000}, 10); err == nil && got < 0 {
			t.Errorf("%q gives the position %d", text, got)
		}
	})
}
