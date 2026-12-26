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

package cabac

import (
	"math/rand/v2"
	"testing"
)

// randomData returns random bytes that the decoder accepts.
//
// Parameters:
//   - size: the number of bytes.
func randomData(size int) []byte {
	random := rand.New(rand.NewPCG(1, 2))
	data := make([]byte, size)
	for i := range data {
		data[i] = byte(random.Uint32())
	}
	data[0] = 1
	return data
}

// TestBits makes sure that the functions for several symbols agree with the function for one symbol.
func TestBits(t *testing.T) {
	var one, many Decoder
	data := randomData(4096)
	if !one.Open(data) || !many.Open(data) {
		t.Fatal("the decoder does not accept the data")
	}
	var states [2]uint8
	for i := range 2000 {
		n := i % 17
		var want uint32
		for range n {
			want = want<<1 | uint32(one.Direct())
		}
		if got := many.Bits(n); got != want {
			t.Fatalf("step %d: Bits(%d) = %#x, want %#x", i, n, got, want)
		}
		if got, want := many.Symbol(&states[0]), one.Symbol(&states[1]); got != want || many.Position() != one.Position() {
			t.Fatalf("step %d: the decoders are different after Bits(%d)", i, n)
		}
	}
}

// BenchmarkDecoder measures the speed of the functions.
func BenchmarkDecoder(b *testing.B) {
	data := randomData(1 << 16)
	var d Decoder
	state := uint8(60)
	for name, read := range map[string]func(){
		"symbol": func() { d.Symbol(&state) }, "direct": func() { d.Direct() }, "bits8": func() { d.Bits(8) },
	} {
		b.Run(name, func(b *testing.B) {
			d.Open(data)
			for b.Loop() {
				if d.next >= len(data) {
					d.Open(data)
				}
				read()
			}
		})
	}
}
