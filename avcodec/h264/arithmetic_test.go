// Tests for the arithmetic decoder of H.264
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

package h264

import (
	"math/rand/v2"
	"slices"
	"testing"
)

// newTestArithmetic makes a decoder with random data.
//
// Parameters:
//   - random: the source of the numbers.
//   - size: the number of bytes.
func newTestArithmetic(random *rand.Rand, size int) *arithmetic {
	data := make([]byte, size)
	for i := range data {
		data[i] = uint8(random.Uint32())
	}
	data[0] &= 0x7F // The decoder refuses larger values.
	a := new(arithmetic)
	if !a.open(data) {
		panic("the data for the test are not correct")
	}
	for i := range a.states {
		a.states[i] = uint8(random.IntN(100))
	}
	return a
}

// TestPositions compares the function, which can be in assembly, with a loop that reads each symbol separately.
func TestPositions(t *testing.T) {
	random := rand.New(rand.NewPCG(1, 2))
	for range 100 {
		got := newTestArithmetic(random, 300)
		want := new(arithmetic)
		*want = *got
		for range 100 { // This is more than the data.
			var a, b [64]uint8
			offsets, ends := significantOffsets[0][:], lastOffsets[:]
			count, expected := got.positions(402, 417, offsets, ends, &a), 0
			for i := range offsets {
				if want.flag(402 + int(offsets[i])) {
					b[expected] = uint8(i)
					expected++
					if want.flag(417 + int(ends[i])) {
						break
					}
				}
				if i == len(offsets)-1 {
					b[expected] = uint8(i + 1)
					expected++
				}
			}
			if count != expected || a != b || got.value != want.value || got.spare != want.spare || got.width != want.width || got.states != want.states {
				t.Fatalf("the function found %d positions, and not %d", count, expected)
			}
		}
	}
}

// TestLevels compares the function, which can be in assembly, with the plain function.
func TestLevels(t *testing.T) {
	random := rand.New(rand.NewPCG(1, 2))
	largest := int32(0)
	for range 300 {
		got := newTestArithmetic(random, 3000)
		for i := range 10 {
			got.states[227+i] = uint8(random.IntN(125)) // Some contexts make long levels probable.
		}
		want := new(arithmetic)
		*want = *got
		for range 100 { // This is more than the data.
			var a, b [64]int32
			count, tables := 1+random.IntN(64), &levelContexts[random.IntN(2)]
			got.levels(227, tables, a[:count])
			want.levelsPlain(227, tables, b[:count])
			if a != b || got.value != want.value || got.spare != want.spare || got.width != want.width || got.states != want.states {
				t.Fatalf("the function found the levels %d, and not %d", a, b)
			}
			largest = max(largest, slices.Max(a[:]))
		}
	}
	if largest < 100 {
		t.Errorf("the largest level in the test is only %d", largest)
	}
}

// BenchmarkArithmetic measures the time to read the positions and the levels in a block, and the time for one symbol.
func BenchmarkArithmetic(b *testing.B) {
	a := newTestArithmetic(rand.New(rand.NewPCG(1, 2)), 1<<16)
	start := *a
	var to [64]uint8
	b.Run("positions", func(b *testing.B) {
		for b.Loop() {
			if a.next >= len(a.data) {
				*a = start
			}
			a.positions(402, 417, significantOffsets[0][:], lastOffsets[:], &to)
		}
	})
	b.Run("levels", func(b *testing.B) {
		var to [64]int32
		for b.Loop() {
			if a.next >= len(a.data) {
				*a = start
			}
			a.levels(227, &levelContexts[0], to[:16])
		}
	})
	b.Run("symbol", func(b *testing.B) {
		for i := 0; b.Loop(); i++ {
			if a.next >= len(a.data) {
				*a = start
			}
			a.symbol(i & 63)
		}
	})
}
