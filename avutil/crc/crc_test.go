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

package crc

import (
	"math/rand/v2"
	"testing"
)

// TestCheckValues compares each check with its published result for the text "123456789".
func TestCheckValues(t *testing.T) {
	for _, test := range []struct {
		name        string
		table       *Table
		first, want uint32
	}{
		{"SMBUS", ATM8, 0, 0xF4},
		{"SAE-J1850 without its last inversion", EBU8, 0xFF, 0xB4},
		{"UMTS", ANSI16, 0, 0xFEE8},
		{"XMODEM", CCITT16, 0, 0x31C3},
		{"OPENPGP", IEEE24, 0xB704CE, 0x21CF02},
		{"MPEG-2", IEEE32, 0xFFFFFFFF, 0x0376E6E7},
	} {
		if got := test.table.Update(test.first, []byte("123456789")); got != test.want {
			t.Errorf("%s: got %#x, want %#x", test.name, got, test.want)
		}
	}
	if got := ANSI16Reflected.Update(0, []byte("123456789")); got != 0xBB3D {
		t.Errorf("ARC: got %#x, want 0xbb3d", got)
	}
}

// TestParts verifies that the size of the calls has no effect on the result.
func TestParts(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	data := make([]byte, 1000)
	for i := range data {
		data[i] = byte(r.Uint32())
	}
	for _, table := range []interface {
		Update(uint32, []byte) uint32
	}{ATM8, ANSI16, IEEE24, IEEE32, ANSI16Reflected} {
		want := table.Update(0, data)
		got, rest := uint32(0), data
		for len(rest) > 0 {
			n := min(1+r.IntN(30), len(rest))
			got, rest = table.Update(got, rest[:n]), rest[n:]
		}
		if got != want {
			t.Errorf("got %#x, want %#x", got, want)
		}
	}
}

func BenchmarkUpdate(b *testing.B) {
	data := make([]byte, 8192)
	b.SetBytes(int64(len(data)))
	for b.Loop() {
		ANSI16.Update(0, data)
	}
}
