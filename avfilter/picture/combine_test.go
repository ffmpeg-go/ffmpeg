// Tests of the functions that combine or compare pictures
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

package picture

import (
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/avsuite-go/ffmpeg/internal/kernel"
)

// randomByteRows returns rows with random bytes. Some values are equal in two rows.
//
// Parameters:
//   - random: the source of the values.
//   - count, width: the number of rows and their width.
func randomByteRows(random *rand.Rand, count, width int) [][]uint8 {
	rows := make([][]uint8, count)
	for i := range rows {
		rows[i] = make([]uint8, width)
		for x := range rows[i] {
			if rows[i][x] = uint8(random.Uint32()); i > 0 && random.IntN(4) == 0 {
				rows[i][x] = rows[i-1][x]
			}
		}
	}
	return rows
}

// TestMaskKernels compares the versions of the functions that use masks.
func TestMaskKernels(t *testing.T) {
	random := rand.New(rand.NewPCG(1, 2))
	for i := range 300 {
		rows := randomByteRows(random, 4, 1+i)
		want, got := make([]uint8, 1+i), make([]uint8, 1+i)
		for _, table := range []*kernel.Table[func([]uint8, [][]uint8, int)]{mergeMaskedBytes, selectBytes} {
			first := true
			for name, f := range table.All() {
				if f(got, rows, 8); first {
					copy(want, got)
				}
				if first = false; !slices.Equal(got, want) {
					t.Fatalf("%s: the values are different for the width %d", name, 1+i)
				}
			}
		}
	}
}

// TestBlockSums compares the versions of [sumBlocks].
func TestBlockSums(t *testing.T) {
	random := rand.New(rand.NewPCG(3, 4))
	for count := range 40 {
		a, b := [4][]uint8(randomByteRows(random, 4, 4*count)), [4][]uint8(randomByteRows(random, 4, 4*count))
		want, got := make([]blockSums, count), make([]blockSums, count)
		sumBlocks(want, a, b)
		for name, f := range sumByteBlocks.All() {
			if f(got, a, b); !slices.Equal(got, want) {
				t.Fatalf("%s: the sums are different for %d blocks", name, count)
			}
		}
	}
}

// TestQuickBlends compares the fast functions with the formulas for all pairs of values.
func TestQuickBlends(t *testing.T) {
	a, b, got := make([]uint8, 1<<16), make([]uint8, 1<<16), make([]uint8, 1<<16)
	for i := range a {
		a[i], b[i] = uint8(i>>8), uint8(i)
	}
	for name, f := range quickBlends {
		if done := f(got, a, b); done != len(got) {
			t.Fatalf("%s: the function wrote %d values", name, done)
		}
		for i, v := range got {
			if want := uint8(blendModes[name](int(a[i]), int(b[i]), 255)); v != want {
				t.Fatalf("%s of %d and %d is %d, and not %d", name, a[i], b[i], v, want)
			}
		}
	}
}
