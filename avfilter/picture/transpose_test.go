// Tests of the functions that transpose or blur a picture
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

// testTranspose compares the versions of a function with the definition of a transposition.
//
// Parameters:
//   - t: the test.
//   - table: the versions.
func testTranspose[T uint8 | uint16 | uint32](t *testing.T, table *kernel.Table[squareFunc[T]]) {
	random := rand.New(rand.NewPCG(1, 2))
	for name, f := range table.All() {
		for _, size := range [][2]int{{16, 16}, {48, 32}, {37, 51}, {5, 100}} {
			width, height := size[0], size[1]
			src, dst := make([][]T, height), make([][]T, width)
			for y := range src {
				src[y] = make([]T, width)
				for x := range src[y] {
					src[y][x] = T(random.Uint32())
				}
			}
			for y := range dst {
				dst[y] = make([]T, height)
			}
			transposeRows(dst, src, f)
			for y, row := range src {
				for x, v := range row {
					if dst[x][y] != v {
						t.Fatalf("%s: the value at %d, %d of %v is different", name, x, y, size)
					}
				}
			}
		}
	}
}

// TestTransposeKernels tests the functions for all types.
func TestTransposeKernels(t *testing.T) {
	testTranspose(t, transposeBytes)
	testTranspose(t, transposeWords)
	testTranspose(t, transposeLongs)
}

// testAverage compares the versions of the functions for the mean values.
//
// Parameters:
//   - t: the test.
//   - kernels: the functions.
func testAverage[T uint8 | uint16](t *testing.T, kernels averageKernels[T]) {
	random, limit := rand.New(rand.NewPCG(3, 4)), uint64(^T(0))
	for i := range 2000 {
		width, count := 1+random.IntN(70), 1+2*random.IntN(1+i*10)
		added, removed := make([]T, width), make([]T, width)
		sums, first, last := make([]uint32, width), make([]uint64, width), make([]uint64, width)
		for x := range width {
			added[x], removed[x], sums[x] = T(random.Uint32()), T(random.Uint32()), random.Uint32()
			first[x] = random.Uint64N(1 << 50)
			last[x] = first[x] + random.Uint64N(limit*uint64(count)+1)
			if x%4 == 0 { // The limits between two results are the most difficult values.
				last[x] = first[x] + random.Uint64N(limit)*uint64(count) + uint64(count) - uint64(random.IntN(2))
			}
		}
		wantSums, wantMeans := slices.Clone(sums), make([]T, width)
		moveSums(wantSums, added, removed)
		for x := range wantMeans {
			wantMeans[x] = T((last[x] - first[x]) / uint64(count))
		}
		for name, f := range kernels.move.All() {
			got := slices.Clone(sums)
			if f(got, added, removed); !slices.Equal(got, wantSums) {
				t.Fatalf("%s: the sums are different for the width %d", name, width)
			}
		}
		for name, f := range kernels.mean.All() {
			got := make([]T, width)
			if f(got, first, last, count); !slices.Equal(got, wantMeans) {
				t.Fatalf("%s: the mean values of %d values are different", name, count)
			}
		}
	}
}

// TestAverageKernels tests the functions for the two types.
func TestAverageKernels(t *testing.T) {
	testAverage(t, averageBytes)
	testAverage(t, averageWords)
}

// TestRoundFloats compares the versions of [roundFloatsPlain].
func TestRoundFloats(t *testing.T) {
	values := make([]float32, 1003)
	for i := range values {
		values[i] = float32(i-100) / 4 // Many values are exactly between two integers.
	}
	want := slices.Clone(values)
	roundFloatsPlain(want, 2, 255)
	for name, f := range roundFloats.All() {
		got := slices.Clone(values)
		if f(got, 2, 255); !slices.Equal(got, want) {
			t.Errorf("%s: the numbers are different", name)
		}
	}
}

// TestDebandRow compares the fast part of the filter with the definition.
func TestDebandRow(t *testing.T) {
	random := rand.New(rand.NewPCG(5, 6))
	for i := range 200 {
		p := debandPlane[uint8]{stride: 64, width: 50, height: 30, threshold: i % 9}
		p.data = make([]uint8, p.stride*p.height)
		for x := range p.data {
			p.data[x] = uint8(100 + random.IntN(9))
		}
		reach := random.IntN(20)
		offsets := make([][2]int32, p.width)
		for x := range offsets {
			offsets[x] = [2]int32{int32(random.IntN(2*reach+1) - reach), int32(random.IntN(2*reach+1) - reach)}
		}
		for y := range p.height {
			got := slices.Clone(p.data[y*p.stride:][:p.width])
			want := slices.Clone(got)
			for x := range want {
				if mean, small := p.mean(x, y, offsets[x], i&1 == 0); small {
					want[x] = mean
				}
			}
			if p.change(got, y, offsets, reach, i&1 == 0); !slices.Equal(got, want) {
				t.Fatalf("the row %d is different for the threshold %d and the distance %d", y, p.threshold, reach)
			}
		}
	}
}
