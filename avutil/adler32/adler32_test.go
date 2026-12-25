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

package adler32

import (
	"bytes"
	"fmt"
	stdlib "hash/adler32"
	"math/rand/v2"
	"testing"
)

// sampleData returns n pseudo-random bytes that are the same in each run.
func sampleData(n int) []byte {
	buf := make([]byte, n)
	rand.NewChaCha8([32]byte{}).Read(buf)
	return buf
}

// TestUpdate compares each version with the Go standard library for each short length and some long ones.
func TestUpdate(t *testing.T) {
	// Bytes of 255 find overflows in the 16-bit sums.
	inputs := map[string][]byte{"random": sampleData(1 << 16), "maximum": bytes.Repeat([]byte{255}, 1<<16)}
	for name, update := range updates.All() {
		for input, data := range inputs {
			t.Run(name+"/"+input, func(t *testing.T) {
				for n := 0; n <= len(data); n += 1 + n/2000*97 {
					if got, want := update(1, data[:n]), stdlib.Checksum(data[:n]); got != want {
						t.Fatalf("length %d: got %#08x, want %#08x", n, got, want)
					}
				}
			})
		}
	}
}

// FuzzUpdate checks that each version accepts data in two parts and agrees with the plain version.
func FuzzUpdate(f *testing.F) {
	f.Add(uint32(0), []byte("ffmpeg"), 3)
	f.Add(uint32(0xffffffff), sampleData(4096), 1000)
	f.Fuzz(func(t *testing.T, adler uint32, data []byte, split int) {
		split = int(uint(split) % uint(len(data)+1))
		want := updatePlain(adler, data)
		for name, update := range updates.All() {
			if got := update(adler, data); got != want {
				t.Errorf("%s: got %#08x, want %#08x", name, got, want)
			}
			if got := update(update(adler, data[:split]), data[split:]); got != want {
				t.Errorf("%s in two parts: got %#08x, want %#08x", name, got, want)
			}
		}
	})
}

// BenchmarkUpdate measures each version for a small packet and for one CIF video frame.
func BenchmarkUpdate(b *testing.B) {
	for _, size := range []int{64, 1024, 352 * 288 * 3 / 2} {
		data := sampleData(size)
		for name, update := range updates.All() {
			b.Run(fmt.Sprintf("%s/%d", name, size), func(b *testing.B) {
				b.SetBytes(int64(size))
				for b.Loop() {
					update(0, data)
				}
			})
		}
	}
}
