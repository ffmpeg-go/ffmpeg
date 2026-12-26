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

package als

import (
	"bytes"
	_ "embed"
	"math/bits"
	"testing"

	"github.com/avsuite-go/ffmpeg/internal/bitio"
	"github.com/avsuite-go/ffmpeg/internal/codectest"
	"github.com/avsuite-go/ffmpeg/internal/testmedia"
)

//go:embed testdata/decoders.txt
var decoders string

// TestDecoders compares the samples with the samples of the C version.
func TestDecoders(t *testing.T) { codectest.CheckList(t, decoders, nil) }

// FuzzDecoders examines that incorrect packets do not cause a panic.
func FuzzDecoders(f *testing.F) { codectest.FuzzList(f, decoders) }

// BenchmarkDecoders measures the speed of the decoder.
func BenchmarkDecoders(b *testing.B) { codectest.BenchmarkDecoders(b, decoders, nil) }

// compress is the opposite of dictionary.read.
//
// Parameters:
//   - data: the bytes.
func compress(data []byte) []byte {
	w := bitio.NewWriter(nil)
	size, codes := leastCodeBits, map[string]int{}
	for i := range firstCode - 2 {
		codes[string([]byte{byte(i)})] = i
	}
	write := func(code int) {
		for i := range size {
			w.Bits(1, uint32(code>>i&1))
		}
	}
	for next := firstCode; len(data) > 0; next++ {
		n := 1
		for n < len(data) {
			if _, isKnown := codes[string(data[:n+1])]; !isKnown {
				break
			}
			n++
		}
		code := codes[string(data[:n])]
		for code >= 1<<size-1 {
			write(1<<size - 1) // The codes become longer.
			size++
		}
		write(code)
		codes[string(data[:min(n+1, len(data))])] = next
		data = data[n:]
	}
	return w.Bytes()
}

// TestDictionary decodes bytes that a simple encoder compressed.
func TestDictionary(t *testing.T) {
	want := testmedia.Noise(20000)
	for i := range want {
		want[i] &= 3
	}
	want = append(want, make([]byte, 5000)...) // Each string in this part is the last string and one more byte.
	d, got := new(dictionary), make([]byte, len(want))
	d.flush()
	r := bitio.NewReader(compress(want))
	if err := d.read(&r, got); err != nil || !bytes.Equal(got, want) {
		t.Errorf("the bytes are different, error %v", err)
	}
	if r.Left() >= 8 {
		t.Errorf("%d bits are left", r.Left())
	}
	// The last code is not in the dictionary, because the third code stops new strings or removes all strings.
	for _, code := range []uint32{freezeCode, flushCode} {
		w := bitio.NewWriter(nil)
		for _, v := range []uint32{1, 2, code, 3, 260} {
			w.Bits(9, bits.Reverse32(v)>>23)
		}
		r := bitio.NewReader(w.Bytes())
		if d.flush(); d.read(&r, got) == nil {
			t.Error("a code that is not in the dictionary gives no error")
		}
	}
}
