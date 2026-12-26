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
	"math"
	"math/bits"
	"math/rand/v2"
	"slices"
	"testing"
)

// field is a number in the test data.
type field struct {
	n int
	v uint64
}

// randomFields makes numbers of all sizes.
func randomFields() []field {
	random := rand.New(rand.NewPCG(1, 2))
	fields := make([]field, 5000)
	for i := range fields {
		n := random.IntN(65)
		v := random.Uint64()
		if n < 64 {
			v &= 1<<n - 1
		}
		fields[i] = field{n, v}
	}
	return fields
}

// TestRoundTrip writes numbers and reads them again.
func TestRoundTrip(t *testing.T) {
	fields := randomFields()
	var w Writer
	var lw LittleWriter
	size := 0
	for _, f := range fields {
		w.Bits64(f.n, f.v)
		lw.Bits(min(f.n, 32), uint32(f.v))
		if f.n > 32 {
			lw.Bits(f.n-32, uint32(f.v>>32))
		}
		size += f.n
		if w.Len() != size || lw.Len() != size {
			t.Fatalf("Len() = %d and %d, want %d", w.Len(), lw.Len(), size)
		}
	}
	r, lr := NewReader(w.Bytes()), NewLittleReader(lw.Bytes())
	for i, f := range fields {
		if got := r.Bits64(f.n); got != f.v {
			t.Fatalf("number %d: got %x, want %x", i, got, f.v)
		}
		if got := lr.Bits64(f.n); got != f.v {
			t.Fatalf("little-endian number %d: got %x, want %x", i, got, f.v)
		}
	}
	if r.Position() != size || r.Left() != -size&7 {
		t.Errorf("Position() = %d, Left() = %d", r.Position(), r.Left())
	}
	r.Skip(50)
	if r.Bits(32) != 0 || r.Bit() != 0 || r.Left() >= 0 {
		t.Error("the bits after the end are not zero")
	}
}

// TestJoin puts fields in two writers and joins the writers. The result must be the same as the result of one writer.
func TestJoin(t *testing.T) {
	fields := randomFields()
	for _, split := range []int{0, 1, 2, 3, 50, len(fields)} {
		var one, first, second Writer
		for i, f := range fields {
			one.Bits64(f.n, f.v)
			if i < split {
				first.Bits64(f.n, f.v)
			} else {
				second.Bits64(f.n, f.v)
			}
		}
		if first.Join(&second); !slices.Equal(first.Bytes(), one.Bytes()) {
			t.Errorf("the bits are different after a split at field %d", split)
		}
	}
}

// TestTruncate writes new bits after it removes some.
func TestTruncate(t *testing.T) {
	var w Writer
	w.Append([]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10})
	w.Truncate(3)
	w.Bits(8, 11)
	if got := w.Bytes(); !slices.Equal(got, []byte{1, 2, 3, 11}) {
		t.Errorf("got %v", got)
	}
}

// TestSpecialNumbers reads signed numbers and runs of zeros.
func TestSpecialNumbers(t *testing.T) {
	var w Writer
	for _, v := range []int32{-1, 0, 5, -8, 7} {
		w.Bits(4, uint32(v))
	}
	zeros := []int{0, 1, 56, 57, 58, 200, 3}
	for _, n := range zeros {
		for range n {
			w.Bits(1, 0)
		}
		w.Flag(true)
	}
	w.Append([]byte{0xAB, 0xCD})
	r := NewReader(w.Bytes())
	for _, want := range []int32{-1, 0, 5, -8, 7} {
		if got := r.Signed(4); got != want {
			t.Errorf("Signed: got %d, want %d", got, want)
		}
	}
	for _, want := range zeros {
		if got := r.Zeros(200); got != want {
			t.Errorf("Zeros: got %d, want %d", got, want)
		}
	}
	if got := r.Bits(16); got != 0xABCD {
		t.Errorf("Append: got %x", got)
	}
	if r = NewReader(make([]byte, 100)); r.Zeros(1<<30) <= 1<<30 {
		t.Error("Zeros found a one in empty data")
	}
	if r = NewReader(nil); r.Signed(0) != 0 {
		t.Error("a number without bits is not zero")
	}
}

// TestVLC writes random symbols and reads them with tables of different sizes.
func TestVLC(t *testing.T) {
	// The codes have lengths from 1 to 20, and there is no code for the last pattern.
	lengths := make([]int8, 20)
	for i := range lengths {
		lengths[i] = int8(i + 1)
	}
	random := rand.New(rand.NewPCG(3, 4))
	symbols := make([]int, 3000)
	var w Writer
	var lw LittleWriter
	list := CodesFromLengths[uint8](lengths, nil)
	for i := range symbols {
		s := random.IntN(len(list))
		symbols[i] = s
		w.Bits(list[s].Length, list[s].Bits)
		for b := list[s].Length - 1; b >= 0; b-- {
			lw.Bits(1, list[s].Bits>>b)
		}
	}
	data, little := w.Bytes(), lw.Bytes()
	for _, size := range []int{1, 3, 5, 9, 20, 22} {
		v, err := NewVLC(size, CodesFromLengths[uint8](lengths, nil))
		if err != nil {
			t.Fatal(err)
		}
		sv, err := NewSwappedVLC(size, CodesFromLengths[uint8](lengths, nil))
		if err != nil {
			t.Fatal(err)
		}
		reversed := CodesFromLengths[uint8](lengths, nil)
		for i, c := range reversed {
			reversed[i].Bits = 0
			for b := range c.Length {
				reversed[i].Bits |= c.Bits >> b & 1 << (c.Length - 1 - b)
			}
		}
		lv, err := NewLittleVLC(size, reversed)
		if err != nil {
			t.Fatal(err)
		}
		r, lr, sr := NewReader(data), NewLittleReader(little), NewLittleReader(little)
		for i, want := range symbols {
			if got := sr.VLC(sv); got != int32(want) {
				t.Fatalf("size %d, swapped symbol %d: got %d, want %d", size, i, got, want)
			}
			if got := r.VLC(v); got != int32(want) {
				t.Fatalf("size %d, symbol %d: got %d, want %d", size, i, got, want)
			}
			if got := lr.VLC(lv); got != int32(want) {
				t.Fatalf("size %d, little-endian symbol %d: got %d, want %d", size, i, got, want)
			}
		}
		if r = NewReader([]byte{0xFF, 0xFF, 0xFF, 0xFF}); r.VLC(v) != -1 {
			t.Errorf("size %d: found a code that does not exist", size)
		}
	}
	for _, bad := range [][]Code{{{0, 1, 0}, {1, 2, 1}}, {{0, 3, 0}, {0, 12, 1}}, {{4, 2, 0}}} {
		if _, err := NewVLC(5, bad); err == nil {
			t.Errorf("the codes %v give no error", bad)
		}
	}
}

// BenchmarkReader measures the time for one number.
func BenchmarkReader(b *testing.B) {
	r := NewReader(make([]byte, 4096))
	for range b.N {
		if r.Bits(7); r.Left() < 7 {
			r.SetPosition(0)
		}
	}
}

// BenchmarkVLC measures the time for one code.
func BenchmarkVLC(b *testing.B) {
	v := MustVLC(9, CodesFromLengths[uint8]([]int8{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}, nil))
	random := rand.New(rand.NewPCG(3, 4))
	data := make([]byte, 4096)
	for i := range data {
		data[i] = byte(random.Uint32())
	}
	r := NewReader(data)
	for range b.N {
		if r.VLC(v); r.Left() < 16 {
			r.SetPosition(0)
		}
	}
}

// TestGolomb writes and reads numbers with all parameters.
func TestGolomb(t *testing.T) {
	r := rand.New(rand.NewPCG(3, 4))
	for k := range 31 {
		w := NewWriter(nil)
		w.Bits(3, 5)
		values := make([]int32, 500)
		for i := range values {
			values[i] = int32(r.Uint32()) >> min(31, r.IntN(32)+max(25-k, 0))
			w.Golomb(Zigzag(values[i]), k)
		}
		data := w.Bytes()
		reader := NewReader(data)
		reader.Skip(3)
		got := make([]int32, len(values))
		if !reader.SignedGolombs(got, k, 1<<20, 0) || !slices.Equal(got, values) {
			t.Fatalf("k %d: the values are different", k)
		}
	}
	// A code with limit-1 zeros contains a number of a different size, and one more zero is an error.
	reader := NewReader([]byte{0b0001_1010, 0b0000_1000})
	if v := reader.Golomb(1, 4, 3); v != 0b101+1 {
		t.Errorf("escape: got %d", v)
	}
	if v := reader.Golomb(1, 4, 3); v != NoGolomb {
		t.Errorf("too many zeros: got %d", v)
	}
}

func BenchmarkSignedGolombs(b *testing.B) {
	r := rand.New(rand.NewPCG(3, 4))
	w := NewWriter(nil)
	values := make([]int32, 4096)
	for range values {
		w.Golomb(uint32(r.IntN(2000)), 9)
	}
	data := w.Bytes()
	b.SetBytes(int64(len(values)))
	for b.Loop() {
		reader := NewReader(data)
		reader.SignedGolombs(values, 9, 1<<20, 0)
	}
}

// TestExpGolomb reads the codes from the tables in the H.264 standard and from the LEB128 examples.
func TestExpGolomb(t *testing.T) {
	// The codes are 1, 010, 011, 00100, 00101 and a code with 31 zeros.
	w := NewWriter(nil)
	for _, code := range []struct{ size, value int }{{1, 1}, {3, 2}, {3, 3}, {5, 4}, {5, 5}, {31, 0}, {32, 1 << 31}} {
		w.Bits(code.size, uint32(code.value))
	}
	r, signed := NewReader(w.Bytes()), NewReader(w.Bytes())
	for i, want := range []uint32{0, 1, 2, 3, 4, 1<<31 - 1} {
		if got := r.UE(); got != want {
			t.Errorf("unsigned code %d: got %d, want %d", i, got, want)
		}
	}
	for i, want := range []int32{0, 1, -1, 2, -2} {
		if got := signed.SE(); got != want {
			t.Errorf("signed code %d: got %d, want %d", i, got, want)
		}
	}
	if r = NewReader(nil); r.UE() != math.MaxUint32 {
		t.Error("a code after the end does not give the largest number")
	}
	if r = NewReader([]byte{0xE5, 0x8E, 0x26}); r.LEB128() != 624485 || r.Left() != 0 {
		t.Error("the LEB128 number is not correct")
	}
}

// TestHuffmanCodes checks the sequence of the nodes with the same number.
func TestHuffmanCodes(t *testing.T) {
	counts := []uint32{1, 1, 2, 4, 4}
	for _, test := range []struct {
		isSumFirst, isLastFirst bool
		want                    []Code
	}{
		{false, false, []Code{{0, 2, 2}, {2, 3, 0}, {3, 3, 1}, {2, 2, 3}, {3, 2, 4}}},
		{true, true, []Code{{0, 1, 3}, {8, 4, 1}, {9, 4, 0}, {5, 3, 2}, {3, 2, 4}}},
	} {
		if got := HuffmanCodes(counts, test.isSumFirst, test.isLastFirst); !slices.Equal(got, test.want) {
			t.Errorf("%+v: got %v", test, got)
		}
	}
}

// TestInterleaved compares the codes with a plain version of the reader.
func TestInterleaved(t *testing.T) {
	random := rand.New(rand.NewPCG(1, 2))
	for range 2000 {
		var w Writer
		want := random.Uint32() >> (5 + random.IntN(27))
		for i := bits.Len32(want+1) - 2; i >= 0; i-- {
			w.Bits(2, (want+1)>>i&1)
		}
		w.Bits(1, 1)
		w.Bits(3, 5)
		data := w.Bytes()
		r := NewReader(data)
		if v := r.Interleaved(); v != want || r.Bits(3) != 5 {
			t.Fatalf("Interleaved() = %d, want %d", v, want)
		}
		r = NewReader(data)
		signed := int(want+1) >> 1
		if want&1 == 0 {
			signed = -signed
		}
		if v, ok := r.SignedInterleaved(); ok != (want < 1<<16-1) || ok && v != signed {
			t.Fatalf("SignedInterleaved() = %d, %v, want %d for %d", v, ok, signed, want)
		}
	}
	r := NewReader(make([]byte, 9))
	if _, ok := r.SignedInterleaved(); ok || r.Position() != 0 {
		t.Errorf("a code without an end: %v at %d", ok, r.Position())
	}
}
