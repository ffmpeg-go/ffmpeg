// tests of the blending of two pictures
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
	"bytes"
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/avsuite-go/ffmpeg/internal/kernel"
)

// TestBlendBytes compares all versions of the function with the plain version.
func TestBlendBytes(t *testing.T) {
	random := rand.NewChaCha8([32]byte{})
	for _, size := range []int{0, 1, 31, 32, 33, 100, 1920} {
		dst, src, alphas := make([]byte, size), make([]byte, size), make([]byte, size)
		random.Read(dst)
		random.Read(src)
		random.Read(alphas)
		want := bytes.Clone(dst)
		blendBytesPlain(want, src, alphas)
		for name, f := range blendBytes.All() {
			if got := bytes.Clone(dst); size > 0 {
				if f(got, src, alphas); !bytes.Equal(got, want) {
					t.Errorf("%s: the result for %d bytes is different", name, size)
				}
			}
		}
	}
}

// BenchmarkBlendBytes measures all versions of the function.
func BenchmarkBlendBytes(b *testing.B) {
	dst, src, alphas := make([]byte, 1920), make([]byte, 1920), bytes.Repeat([]byte{100}, 1920)
	for name, f := range blendBytes.All() {
		b.Run(name, func(b *testing.B) {
			b.SetBytes(int64(len(dst)))
			for b.Loop() {
				f(dst, src, alphas)
			}
		})
	}
}

// TestAddWords compares all versions of the function with the plain version. The destination is also the first operand.
func TestAddWords(t *testing.T) {
	random := rand.New(rand.NewPCG(1, 2))
	for _, size := range []int{0, 1, 7, 8, 9, 100} {
		row := make([]uint32, size+1)
		for i := range row {
			row[i] = random.Uint32()
		}
		want := slices.Clone(row)
		addWordsPlain(want[:size], want[:size], want[1:])
		for name, f := range addWords.All() {
			got := slices.Clone(row)
			if f(got[:size], got[:size], got[1:]); !slices.Equal(got, want) {
				t.Errorf("%s: the sums of %d numbers are different", name, size)
			}
		}
	}
}

// randomRows makes rows with random values for the filters that make full pictures from fields.
//
// Parameters:
//   - width: the number of values in a row.
//   - limit: the largest value.
func randomRows(width, limit int) *fieldRows {
	random := rand.New(rand.NewPCG(3, 4))
	row := func() []uint16 {
		values := make([]uint16, width)
		for i := range values {
			// In some parts, all rows are almost equal. Thus the test uses all branches of the filters.
			values[i] = uint16(random.IntN(1 + limit>>(i/40%4*3)))
		}
		return values
	}
	r := &fieldRows{limit: limit, farAbove: row(), farBelow: row()}
	for i := range r.above {
		r.above[i], r.below[i] = row(), row()
	}
	for i := range r.same {
		for j := range r.same[i] {
			r.same[i][j] = row()
		}
	}
	return r
}

// spanFilters are the kernels that make a missing row.
var spanFilters = map[string]*kernel.Table[spanFilter]{"yadif": yadifMiddle, "bwdif": bwdifMiddle}

// TestSpanFilters compares all versions of the filters with the plain versions.
func TestSpanFilters(t *testing.T) {
	for filter, table := range spanFilters {
		for _, width := range []int{7, 21, 22, 23, 500} {
			for _, limit := range []int{255, vectorLimit} {
				r := randomRows(width, limit)
				for _, spatial := range []bool{false, true} {
					want := make([]uint16, width)
					for name, f := range table.All() {
						got := make([]uint16, width)
						f(got, r, 3, width-3, spatial)
						if name == "plain" {
							want = got
						} else if !slices.Equal(got, want) {
							t.Errorf("%s, %s: the row with %d values and the limit %d is different", filter, name, width, limit)
						}
					}
				}
			}
		}
	}
}

// westonFilter is the complex filter of w3fdif.
var westonFilter = weston{near: 17236, far: -852, high: [3]int32{5570, -3801, 1016}}

// TestWestonRows compares all versions of the function with the plain version.
func TestWestonRows(t *testing.T) {
	for _, width := range []int{1, 15, 16, 17, 500} {
		for _, limit := range []int{255, vectorLimit} {
			r, want := randomRows(width, limit), make([]uint16, width)
			westonRowPlain(want, r, westonFilter)
			for name, f := range westonRows.All() {
				got := make([]uint16, width)
				if f(got, r, westonFilter); !slices.Equal(got, want) {
					t.Errorf("%s: the row with %d values and the limit %d is different", name, width, limit)
				}
			}
		}
	}
}

// BenchmarkWestonRows measures all versions of the function.
func BenchmarkWestonRows(b *testing.B) {
	r, dst := randomRows(1920, 255), make([]uint16, 1920)
	for name, f := range westonRows.All() {
		b.Run(name, func(b *testing.B) {
			b.SetBytes(int64(len(dst)))
			for b.Loop() {
				f(dst, r, westonFilter)
			}
		})
	}
}

// BenchmarkSpanFilters measures all versions of the filters.
func BenchmarkSpanFilters(b *testing.B) {
	r, dst := randomRows(1920, 255), make([]uint16, 1920)
	for filter, table := range spanFilters {
		for name, f := range table.All() {
			b.Run(filter+"/"+name, func(b *testing.B) {
				b.SetBytes(int64(len(dst)))
				for b.Loop() {
					f(dst, r, 3, len(dst)-3, true)
				}
			})
		}
	}
}

// TestConvertRow compares all versions of the conversions with the plain versions.
func TestConvertRow(t *testing.T) {
	src := make([]uint8, 100)
	rand.NewChaCha8([32]byte{}).Read(src)
	for _, size := range []int{0, 1, 15, 16, 17, 100} {
		for name, f := range widen.All() {
			for name2, f2 := range narrow.All() {
				wide, got := make([]uint16, size), make([]uint8, size)
				f(wide, src[:size])
				if f2(got, wide); !bytes.Equal(got, src[:size]) {
					t.Errorf("%s, %s: the conversion of %d values is different", name, name2, size)
				}
			}
		}
	}
}

// TestFadeBytes compares all versions of the function with the plain version.
func TestFadeBytes(t *testing.T) {
	random := rand.New(rand.NewPCG(5, 6))
	for _, size := range []int{0, 1, 15, 16, 17, 300} {
		a, b := make([]uint8, size), make([]uint8, size)
		for i := range a {
			a[i], b[i] = uint8(random.Uint32()), uint8(random.Uint32())
		}
		for _, weight := range []float32{0, 0.3, 0.77, 1} {
			want := make([]uint8, size)
			fadeRow(want, a, b, weight)
			for name, f := range fadeBytes.All() {
				got := make([]uint8, size)
				if f(got, a, b, weight); !bytes.Equal(got, want) {
					t.Errorf("%s: the result for %d values and the factor %v is different", name, size, weight)
				}
			}
		}
	}
}
