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

package bitio

import (
	"bytes"
	"testing"
)

// TestBytes reads numbers of all sizes, and numbers that are not complete.
func TestBytes(t *testing.T) {
	b := NewBytes([]byte{1, 2, 3, 4, 5, 6, 7, 8, 9})
	for _, test := range []struct {
		name      string
		start     int
		read      func() uint64
		want      uint64
		wantAfter int
	}{
		{"Byte", 0, func() uint64 { return uint64(b.Byte()) }, 1, 1},
		{"PeekByte", 1, func() uint64 { return uint64(b.PeekByte()) }, 2, 1},
		{"Little16", 0, func() uint64 { return uint64(b.Little16()) }, 0x0201, 2},
		{"Little24", 0, func() uint64 { return uint64(b.Little24()) }, 0x030201, 3},
		{"Little32", 0, func() uint64 { return uint64(b.Little32()) }, 0x04030201, 4},
		{"Little64", 0, b.Little64, 0x0807060504030201, 8},
		{"Big16", 0, func() uint64 { return uint64(b.Big16()) }, 0x0102, 2},
		{"Big24", 0, func() uint64 { return uint64(b.Big24()) }, 0x010203, 3},
		{"Big32", 0, func() uint64 { return uint64(b.Big32()) }, 0x01020304, 4},
		{"Big64", 1, b.Big64, 0x0203040506070809, 9},
		{"last Byte", 9, func() uint64 { return uint64(b.Byte()) }, 0, 9},
		{"short Big16", 8, func() uint64 { return uint64(b.Big16()) }, 0, 9},
		{"short Little32", 6, func() uint64 { return uint64(b.Little32()) }, 0, 9},
	} {
		b.Seek(test.start)
		if got := test.read(); got != test.want || b.Position() != test.wantAfter {
			t.Errorf("%s: got %#x at %d, want %#x at %d", test.name, got, b.Position(), test.want, test.wantAfter)
		}
	}
	b.Seek(100)
	b.Skip(-3)
	if got := b.Next(5); !bytes.Equal(got, []byte{7, 8, 9}) || b.Left() != 0 {
		t.Errorf("got % x, and %d bytes remain", got, b.Left())
	}
}
