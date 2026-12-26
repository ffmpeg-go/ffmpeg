// Tests for units with start codes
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

package nal

import (
	"bytes"
	"slices"
	"testing"
)

// TestUnits finds units with the two forms of start codes.
func TestUnits(t *testing.T) {
	for _, c := range []struct {
		data string
		want []string
	}{
		{"", nil}, {"abc", nil}, {"\x00\x00\x01", nil}, {"\x00\x00\x01a", []string{"a"}},
		{"\x00\x00\x00\x01ab\x00\x00\x01c\x00\x00\x00\x00\x01d\x00", []string{"ab", "c", "d"}},
		{"junk\x00\x00\x01a\x00\x00\x03b", []string{"a\x00\x00\x03b"}},
	} {
		var got []string
		for unit := range Units([]byte(c.data)) {
			got = append(got, string(unit))
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%q: got %q, want %q", c.data, got, c.want)
		}
	}
	got := AppendWithSizes([]byte("x"), []byte("\x00\x00\x01ab\x00\x00\x01c"))
	if want := "x\x00\x00\x00\x02ab\x00\x00\x00\x01c"; string(got) != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

// TestPayload removes the bytes that prevent start codes in the data.
func TestPayload(t *testing.T) {
	for _, c := range []struct {
		unit   string
		header int
		want   string
	}{
		{"", 2, ""}, {"a", 2, "a"}, {"ab\x00\x00\x03\x01", 2, "ab\x00\x00\x01"}, {"\x00\x00\x03x", 2, "\x00\x00\x03x"},
		{"\x00\x00\x03\x00\x00\x03", 0, "\x00\x00\x00\x00"},
	} {
		if got := Payload([]byte(c.unit), c.header); string(got) != c.want {
			t.Errorf("%q: got %q, want %q", c.unit, got, c.want)
		}
	}
}

// TestAppendPayload adds the bytes that prevent start codes, and removes them again.
func TestAppendPayload(t *testing.T) {
	for payload, want := range map[string]string{
		"": "", "a": "a", "\x00\x00": "\x00\x00", "\x00\x00\x01": "\x00\x00\x03\x01", "\x00\x00\x04": "\x00\x00\x04",
		"\x00\x00\x00\x00\x00": "\x00\x00\x03\x00\x00\x03\x00", "a\x00\x00\x03b": "a\x00\x00\x03\x03b",
	} {
		got := AppendPayload(nil, []byte(payload))
		if string(got) != want || string(Payload(got, 0)) != payload {
			t.Errorf("%q: got %q, want %q", payload, got, want)
		}
	}
}

// BenchmarkUnits finds the units in a large picture.
func BenchmarkUnits(b *testing.B) {
	data := bytes.Repeat([]byte("\x00\x00\x01"+string(bytes.Repeat([]byte("a\x00b"), 5000))), 8)
	b.SetBytes(int64(len(data)))
	for b.Loop() {
		for range Units(data) {
		}
	}
}
