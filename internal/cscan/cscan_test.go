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

package cscan

import "testing"

// TestScan compares the results with those of sscanf in glibc.
func TestScan(t *testing.T) {
	for _, c := range []struct {
		text, format string
		count        int
		numbers      [4]int
	}{
		{"1:02:03.45", "%d:%02d:%02d.%02d", 4, [4]int{1, 2, 3, 45}},
		{" 1: 2:-3.456", "%d:%02d:%02d.%02d", 4, [4]int{1, 2, -3, 45}},
		{"1:02", "%d:%d:%d", 2, [4]int{1, 2}},
		{"&H00FF10&", "&H%x&%n", 1, [4]int{0xFF10, 9}},
		{"99999999999999999999 4294967297", "%d %u", 2, [4]int{-1, 1}},
		{"0x1F x", "%x%n", 1, [4]int{0x1F, 4}},
		{"5abc", "%*1d%d", 0, [4]int{}},
		{"a\tb", "a b%n", 0, [4]int{3}},
	} {
		var n [4]int
		if count := Scan(c.text, c.format, &n[0], &n[1], &n[2], &n[3]); count != c.count || n != c.numbers {
			t.Errorf("Scan(%q, %q) = %d, %v, want %d, %v", c.text, c.format, count, n, c.count, c.numbers)
		}
	}
	// A number with an exponent that has no digits is not correct.
	for text, count := range map[string]int{"2e3": 1, "2e": 0, "2e+x": 0, "2x": 1} {
		var number float32
		if got := Scan(text, "%f", &number); got != count {
			t.Errorf("Scan(%q) = %d, want %d", text, got, count)
		}
	}
	var word, other string
	var letter byte
	var number float32
	if n := Scan("[V4+ Styles]x-1.5e1", "[%15[0-9A-Za-z+ ]]%c%f%[^a]", &word, &letter, &number, &other); n != 3 {
		t.Errorf("got %d values", n)
	}
	if word != "V4+ Styles" || letter != 'x' || number != -15 {
		t.Errorf("got %q, %q, %v", word, letter, number)
	}
}
