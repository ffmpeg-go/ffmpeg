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

package swscale

import (
	"encoding/binary"
	"math"
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/kernel"
)

// checkVariants compares each version of a function with the plain version.
//
// Parameters:
//   - t: the test.
//   - table: the versions of the function.
//   - run: calls one version and returns its output.
func checkVariants[F any, T comparable](t *testing.T, table *kernel.Table[F], run func(f F) []T) {
	t.Helper()
	var want []T
	for name, f := range table.All() {
		got := run(f)
		if want == nil {
			want = got
		} else if !slices.Equal(got, want) {
			t.Fatalf("%s: the output is different from the output of the plain version", name)
		}
	}
}

// randomSamples returns values that use the full range of a type.
//
// Parameters:
//   - random: the source of the values.
//   - count: the number of values.
func randomSamples[T sample | line](random *rand.Rand, count int) []T {
	values := make([]T, count)
	for i := range values {
		values[i] = T(random.Uint32())
	}
	return values
}

// checkLine compares the versions of [scaleLine] with filters of all sizes.
//
// Parameters:
//   - t: the test.
//   - table: the versions of the function.
//   - shift: the shift for the type of the input.
func checkLine[S sample](t *testing.T, table *kernel.Table[func([]int16, []S, *filterBank, int)], shift int) {
	random := rand.New(rand.NewPCG(1, 2))
	for _, algorithm := range []Flags{Point, FastBilinear, Bilinear, Bicubic, Lanczos, Area} {
		for _, sizes := range [][2]int{{64, 64}, {64, 13}, {13, 64}, {200, 101}, {317, 40}, {1920, 77}, {9, 1000}} {
			bank, err := newFilterBank(axis{
				source: sizes[0], target: sizes[1], step: (int64(sizes[0])<<16 + int64(sizes[1])/2) / int64(sizes[1]),
				unity: 1 << 14, algorithm: algorithm, parameters: [2]float64{DefaultParameter, DefaultParameter},
			})
			if err != nil {
				t.Fatal(err)
			}
			if !slices.IsSorted(bank.positions) {
				t.Fatalf("the positions of the filters decrease for %d to %d", sizes[0], sizes[1])
			}
			src := slices.Clip(randomSamples[S](random, sizes[0]))
			if shift < 15 { // These samples have 15 bits or less.
				for i := range src {
					src[i] = S(int(src[i]) & (1<<15 - 1))
				}
			}
			checkVariants(t, table, func(f func([]int16, []S, *filterBank, int)) []int16 {
				dst := make([]int16, sizes[1])
				f(dst, src, bank, shift)
				return dst
			})
		}
	}
}

// TestVariants makes sure that the functions with vectors give the same output as the plain functions.
func TestVariants(t *testing.T) {
	t.Run("bytes", func(t *testing.T) { checkLine(t, scaleBytes, 7) })
	t.Run("words", func(t *testing.T) { checkLine(t, scaleWords, 15) })
	random := rand.New(rand.NewPCG(3, 4))
	t.Run("mix", func(t *testing.T) {
		for size := range 12 {
			lines := make([][]int16, size)
			for i := range lines {
				lines[i] = randomSamples[int16](random, 45)
			}
			filter := make([]int16, size)
			for i := range filter {
				filter[i] = int16(random.IntN(1<<12) - 1<<10)
			}
			bias := [8]int32{1, 200, 3000, 40000, 5, 60, 700, 8000}
			checkVariants(t, mixWords, func(f func([]int32, [][]int16, []int16, *[8]int32, int)) []int32 {
				dst := make([]int32, 45)
				f(dst, lines, filter, &bias, size)
				return dst
			})
			checkVariants(t, mixBytes, func(f func([]byte, [][]int16, []int16, *[8]int32, int)) []byte {
				dst := make([]byte, 45)
				f(dst, lines, filter, &bias, 12+size)
				return dst
			})
		}
	})
	t.Run("small words", func(t *testing.T) { checkLine(t, scaleWords, 9) })
	t.Run("pack words", func(t *testing.T) {
		values := randomSamples[int32](random, 45)
		for shift := range 25 {
			checkVariants(t, packWords, func(f func([]byte, []int32, int, int)) []byte {
				dst := make([]byte, 90)
				f(dst, values, shift, 1<<10-1)
				return dst
			})
		}
	})
	t.Run("colors", func(t *testing.T) {
		src := randomSamples[uint8](random, 45*4)
		c := newRGBToYUV(defaultMatrix)
		for _, f := range []packedRGB{{3, [3]int{0, 1, 2}}, {3, [3]int{2, 1, 0}}, {4, [3]int{1, 2, 3}}, {4, [3]int{2, 1, 0}}} {
			for _, sum := range []colorSum{{c.y, 16<<15 + 1<<8, 9, false}, {c.u, 128<<15 + 1<<8, 9, false}, {c.v, 256<<15 + 2<<8, 10, true}} {
				checkVariants(t, sumColors, func(call func([]uint16, []byte, *packedRGB, colorSum)) []uint16 {
					dst, count := make([]uint16, 45+16), 45
					if sum.half {
						count = 22
					}
					call(dst[:count], src[:45*f.step], &f, sum)
					call(dst[45:][:8], src[:16*f.step], &f, sum) // The vectors read all pixels.
					return dst
				})
			}
		}
	})
	t.Run("pack", func(t *testing.T) {
		for _, count := range []int{0, 7, 8, 100} {
			values := randomSamples[int32](random, count)
			for shift := range 25 {
				checkVariants(t, packBytes, func(f func([]byte, []int32, int)) []byte {
					dst := make([]byte, count)
					f(dst, values, shift)
					return dst
				})
			}
		}
	})
}

// TestLevels makes sure that the formula for RGB gives the same pixels as the tables.
func TestLevels(t *testing.T) {
	random := rand.New(rand.NewPCG(5, 6))
	const width = 67
	for _, name := range []string{"rgb24", "bgr24", "rgba", "bgra", "argb", "abgr"} {
		pixelFormat, err := avutil.ParsePixelFormat(name)
		if err != nil {
			t.Fatal(err)
		}
		for i := range 200 {
			change := noAdjustment
			if i > 1 {
				scale := func() int64 { return int64(1<<15 + random.IntN(1<<16)) } // From 0.5 to 1.5.
				change = adjustment{int64(random.IntN(1<<13) - 1<<12), scale(), scale()}
			}
			colors := newYUVToRGB(defaultMatrix, i&1 != 0, change, describe(pixelFormat), i&2 != 0)
			if colors.formula == nil {
				if i < 2 {
					t.Fatalf("%s has no formula", name)
				}
				continue
			}
			y, u, v := randomSamples[uint8](random, width), randomSamples[uint8](random, width/2+1), randomSamples[uint8](random, width/2+1)
			checkVariants(t, levelBytes, func(f levelRow[uint8]) []byte {
				dst := make([]byte, width*colors.formula.size)
				f(dst, y, u, v, colors)
				return dst
			})
			// The scaler can make values that are a little out of range.
			widen := func(samples []uint8) []int32 {
				values := make([]int32, len(samples))
				for i, v := range samples {
					values[i] = int32(v)*3/2 - 64
				}
				return values
			}
			checkVariants(t, levelValues, func(f levelRow[int32]) []byte {
				dst := make([]byte, width*colors.formula.size)
				f(dst, widen(y), widen(u), widen(v), colors)
				return dst
			})
		}
	}
}

// TestLoadWords compares the function that reads four samples together with a loop for one sample.
func TestLoadWords(t *testing.T) {
	random := rand.New(rand.NewPCG(7, 8))
	src := make([]byte, 2*31)
	for i := range src {
		src[i] = byte(random.Uint32())
	}
	for shift := range 16 {
		for _, mask := range []uint32{math.MaxUint16, 1<<10 - 1, math.MaxUint32} {
			for width := range len(src)/2 + 1 {
				got, want := make([]uint16, width), make([]uint16, width)
				loadWords(got, src, shift, mask)
				for i := range want {
					want[i] = uint16(uint32(binary.LittleEndian.Uint16(src[2*i:])) >> shift & mask)
				}
				if !slices.Equal(got, want) {
					t.Fatalf("shift %d, mask %#x, width %d: got %v, want %v", shift, mask, width, got, want)
				}
			}
		}
	}
}
