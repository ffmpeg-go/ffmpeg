// Tests for LZO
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

package lzo

import (
	"errors"
	"testing"
)

// TestDecode decompresses literals and copies.
func TestDecode(t *testing.T) {
	end := "\x11\x00\x00"
	for _, c := range []struct{ name, in, want string }{
		{"literals", "\x14abc" + end, "abc"},
		{"repeated text", "\x14abc\x24\x08\x00" + end, "abcabcabc"},
	} {
		got, err := Decode([]byte(c.in), 100)
		if err != nil || string(got) != c.want {
			t.Errorf("%s: got %q and %v, want %q", c.name, got, err, c.want)
		}
		if _, err := Decode([]byte(c.in), 2); !errors.Is(err, ErrFull) {
			t.Errorf("%s: a small limit gives the error %v", c.name, err)
		}
		if _, err := Decode([]byte(c.in[:len(c.in)-4]), 100); err == nil {
			t.Errorf("%s: a short input is correct", c.name)
		}
	}
	if _, err := Decode([]byte("\x14abc\x24\x18\x00"+end), 100); err == nil {
		t.Error("a copy from a position before the output is correct")
	}
}

// FuzzDecode decompresses random data.
func FuzzDecode(f *testing.F) {
	f.Add([]byte("\x14abc\x24\x08\x00\x11\x00\x00"))
	f.Fuzz(func(t *testing.T, data []byte) {
		if got, _ := Decode(data, 5000); len(got) > 5000 {
			t.Errorf("the output has %d bytes", len(got))
		}
	})
}
