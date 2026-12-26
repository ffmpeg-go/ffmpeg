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

package losslessvideo

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// randomRow returns samples with a limited number of bits.
//
// Parameters:
//   - r: the source of the numbers.
//   - count: the number of samples.
//   - mask: the bits that a sample can have.
func randomRow[T Sample](r *rand.Rand, count int, mask T) []T {
	row := make([]T, count)
	for i := range row {
		row[i] = T(r.Uint32()) & mask
	}
	return row
}

// testRows compares the additions of rows with the sum for each sample.
//
// Parameters:
//   - t: the test.
//   - mask: the bits that a sample can have.
func testRows[T Sample](t *testing.T, mask T) {
	r := rand.New(rand.NewPCG(1, uint64(mask)))
	for count := range 40 {
		a, b, c := randomRow(r, count, mask), randomRow(r, count+3, mask), randomRow(r, count, mask)
		sum, centered, gradient := slices.Clone(a), slices.Clone(a), make([]T, count)
		AddRow(sum, b, mask)
		AddCenteredRow(centered, b, mask)
		AddGradient(gradient, b, c, 0, mask)
		left, corner := T(0), T(0)
		for i := range count {
			if want := (a[i] + b[i]) & mask; sum[i] != want {
				t.Fatalf("AddRow with %d samples: sample %d is %d and not %d", count, i, sum[i], want)
			}
			if want := (a[i] + b[i] - mask/2 - 1) & mask; centered[i] != want {
				t.Fatalf("AddCenteredRow with %d samples: sample %d is %d and not %d", count, i, centered[i], want)
			}
			want := (left + b[i] - corner + c[i]) & mask
			if gradient[i] != want {
				t.Fatalf("AddGradient with %d samples: sample %d is %d and not %d", count, i, gradient[i], want)
			}
			left, corner = want, b[i]
		}
	}
}

// TestRows examines the additions for all sizes of a sample.
func TestRows(t *testing.T) {
	testRows[uint8](t, 0xff)
	for _, bits := range []int{9, 10, 12, 14, 16} {
		testRows(t, uint16(1)<<bits-1)
	}
}

// TestMedian examines the two types of the gradient. Here the gradient is 240 + 250 - 10 = 480, or 224 if it wraps.
func TestMedian(t *testing.T) {
	for wrap, want := range map[int]uint8{-1: 250, 0xff: 240} {
		got := []uint8{0}
		AddMedian(got, []uint8{250}, []uint8{0}, &Neighbors[uint8]{Left: 240, Corner: 10}, 0xff, wrap)
		if got[0] != want {
			t.Errorf("with the gradient mask %#x, the result is %d and not %d", wrap, got[0], want)
		}
	}
}

// skewed has the lengths of a complete set of codes for eight symbols. Some symbols have no code.
var skewed = []uint8{3, 0, 1, 14, 14, 13, 2, 4, 5, 0, 6, 7, 8, 9, 10, 11, 12}

// encode returns a bitstream with random symbols and the symbols.
//
// Parameters:
//   - codes: the code for each symbol, or an empty string.
//   - count: the number of symbols.
func encode[T Sample](codes []string, count int) (data []byte, symbols []T) {
	r := rand.New(rand.NewPCG(2, 3))
	w := bitio.NewWriter(nil)
	for len(symbols) < count {
		i := r.IntN(len(codes))
		if codes[i] == "" {
			continue
		}
		symbols = append(symbols, T(i))
		for _, bit := range codes[i] {
			w.Bits(1, uint32(bit-'0'))
		}
	}
	return w.Bytes(), symbols
}

// codeStrings returns the codes for lengths. A longer code has a smaller value.
//
// Parameters:
//   - lengths: the lengths.
//   - descending: refer to [NewCodes].
func codeStrings(lengths []uint8, descending bool) []string {
	codes := make([]string, len(lengths))
	next := uint64(0)
	for n := 32; n > 0; n-- {
		for i := range lengths {
			if descending {
				i = len(lengths) - 1 - i
			}
			if int(lengths[i]) == n {
				codes[i] = fmt.Sprintf("%0*b", n, next>>(32-n))
				next += 1 << (32 - n)
			}
		}
	}
	return codes
}

// testTable decodes random symbols.
//
// Parameters:
//   - t: the test.
//   - descending: refer to [NewCodes].
func testTable[T Sample](t *testing.T, descending bool) {
	const count = 1001
	data, want := encode[T](codeStrings(skewed, descending), count)
	codes, err := NewCodes(skewed, descending)
	if err != nil {
		t.Fatal(err)
	}
	r := bitio.NewReader(data)
	got := make([]T, count)
	if !NewTable[T](codes).ReadRow(&r, got, 0) || !slices.Equal(got, want) {
		t.Errorf("the decoder does not give the symbols of the encoder (descending: %t)", descending)
	}
	joint := NewJoint(codes, codes, codes)
	r = bitio.NewReader(data)
	for i := 0; i+3 <= count; i += 3 {
		if v := joint.Read(&r); v != uint32(want[i])|uint32(want[i+1])<<8|uint32(want[i+2])<<16 {
			t.Fatalf("group %d is not correct (descending: %t)", i/3, descending)
		}
	}
}

// TestTable examines the tables for codes.
func TestTable(t *testing.T) {
	for _, descending := range []bool{false, true} {
		testTable[uint8](t, descending)
		testTable[uint16](t, descending)
	}
}

// TestIncorrectCodes examines lengths that cannot give a set of codes.
func TestIncorrectCodes(t *testing.T) {
	for _, lengths := range [][]uint8{{1, 1, 1}, {2, 1}, {33}} {
		if _, err := NewCodes(lengths, false); err == nil {
			t.Errorf("there is no error for the lengths %d", lengths)
		}
	}
}

// TestSwapWords examines data with an incomplete group at the end.
func TestSwapWords(t *testing.T) {
	want := []byte{4, 3, 2, 1, 8, 7, 6, 5, 12, 11, 10, 9, 0, 0}
	if got := SwapWords(nil, []byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14}); !slices.Equal(got, want) {
		t.Errorf("the result is %d and not %d", got, want)
	}
}

// BenchmarkRead measures the speed of the table with groups of symbols.
func BenchmarkRead(b *testing.B) {
	lengths := make([]uint8, 256)
	for i := range lengths {
		switch {
		case i < 8: // Half of all codes in random data are for these symbols.
			lengths[i] = 4
		case i < 24:
			lengths[i] = 8
		case i < 248:
			lengths[i] = 9
		}
	}
	codes, err := NewCodes(lengths, false)
	if err != nil {
		b.Fatal(err)
	}
	table := NewTable[uint8](codes)
	data := make([]byte, 1<<14)
	for i := range data {
		data[i] = byte(rand.Uint32())
	}
	row := make([]uint8, 1920)
	b.SetBytes(int64(len(row)))
	for b.Loop() {
		r := bitio.NewReader(data)
		table.Read(&r, row)
	}
}

// BenchmarkRows measures the speed of the predictions.
func BenchmarkRows(b *testing.B) {
	r := rand.New(rand.NewPCG(1, 1))
	const mask = 0xff
	dst, above, diffs := make([]uint8, 1920), randomRow[uint8](r, 1920, mask), randomRow[uint8](r, 1920, mask)
	for name, add := range map[string]func(){
		"left":     func() { AddLeft(dst, diffs, 0, mask) },
		"row":      func() { AddRow(dst, above, mask) },
		"gradient": func() { AddGradient(dst, above, diffs, 0, mask) },
		"median":   func() { AddMedian(dst, above, diffs, &Neighbors[uint8]{}, mask, mask) },
	} {
		b.Run(name, func(b *testing.B) {
			b.SetBytes(int64(len(dst)))
			for b.Loop() {
				add()
			}
		})
	}
}

// TestSwapPairs examines data with an incomplete group at the end.
func TestSwapPairs(t *testing.T) {
	want := []byte{2, 1, 4, 3, 6, 5, 8, 7, 10, 9, 0}
	if got := SwapPairs(nil, []byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11}); !slices.Equal(got, want) {
		t.Errorf("the result is %d and not %d", got, want)
	}
}
