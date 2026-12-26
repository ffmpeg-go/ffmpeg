// Tests for the H.263 headers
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

package h263

import (
	"bytes"
	"testing"

	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// TestAspect reads the codes of the aspect ratio. The code 15 has the ratio in the next 16 bits.
func TestAspect(t *testing.T) {
	for _, c := range []struct {
		data []byte
		want avutil.Rational
	}{
		{[]byte{0x10, 0, 0}, avutil.Rational{Num: 1, Den: 1}},
		{[]byte{0x20, 0, 0}, avutil.Rational{Num: 12, Den: 11}},
		{[]byte{0xF0, 0x40, 0x30}, avutil.Rational{Num: 4, Den: 3}},
	} {
		r := bitio.NewReader(c.data)
		if got := ReadAspect(&r); got != c.want {
			t.Errorf("%x: got %v, want %v", c.data, got, c.want)
		}
		w := bitio.NewWriter(nil)
		if WriteAspect(&w, c.want); !bytes.Equal(w.Bytes(), bytes.TrimRight(c.data, "\x00")) {
			t.Errorf("%v: wrote %x, want %x", c.want, w.Bytes(), c.data)
		}
	}
}
