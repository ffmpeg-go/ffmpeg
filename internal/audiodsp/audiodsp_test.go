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

package audiodsp

import (
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/avsuite-go/ffmpeg/internal/kernel"
)

// noise makes random samples.
//
// Parameters:
//   - n: the number of samples.
func noise(n int) []float32 {
	r := rand.New(rand.NewPCG(1, uint64(n)))
	samples := make([]float32, n)
	for i := range samples {
		samples[i] = r.Float32()*2 - 1
	}
	return samples
}

// TestKernels compares the vector versions with the plain versions for different lengths.
func TestKernels(t *testing.T) {
	for _, n := range []int{4, 8, 60, 64, 128, 480} {
		last, next, window := noise(n), noise(n + 1)[1:], noise(2*n)
		want := make([]float32, 2*n)
		overlap(want, last, next, window)
		for name, f := range Overlap.All() {
			got := make([]float32, 2*n)
			f(got, last, next, window)
			if !slices.Equal(got, want) {
				t.Errorf("%s: the overlap of %d samples is different", name, n)
			}
		}
		half := window[:n]
		applyWindow(want, last, next, half)
		for name, f := range Window.All() {
			got := make([]float32, 2*n)
			f(got, last, next, half)
			if !slices.Equal(got, want) {
				t.Errorf("%s: the window of %d samples is different", name, n)
			}
		}
		scale(want, window, 0.3)
		for name, f := range Scale.All() {
			got := make([]float32, 2*n)
			f(got, window, 0.3)
			if !slices.Equal(got, want) {
				t.Errorf("%s: the scale of %d samples is different", name, n)
			}
		}
		clear(want)
		copy(want, last)
		mulAdd(want, window, 0.3)
		for name, f := range MulAdd.All() {
			got := make([]float32, 2*n)
			copy(got, last)
			f(got, window, 0.3)
			if !slices.Equal(got, want) {
				t.Errorf("%s: the sum of %d samples is different", name, n)
			}
		}
		clear(want)
		copy(want, last)
		multiply(want, window)
		for name, f := range Multiply.All() {
			got := make([]float32, 2*n)
			copy(got, last)
			if f(got, window); !slices.Equal(got, want) {
				t.Errorf("%s: the product of %d samples is different", name, n)
			}
		}
		sum, difference := slices.Clone(last), slices.Clone(next)
		butterfly(sum, difference)
		for name, f := range Butterfly.All() {
			a, b := slices.Clone(last), slices.Clone(next)
			f(a, b)
			if !slices.Equal(a, sum) || !slices.Equal(b, difference) {
				t.Errorf("%s: the butterfly of %d samples is different", name, n)
			}
		}
	}
}

// integers makes random 16-bit integers.
//
// Parameters:
//   - n: the number of integers.
//   - seed: selects the integers.
func integers(n int, seed uint64) []int16 {
	r := rand.New(rand.NewPCG(seed, uint64(n)))
	list := make([]int16, n)
	for i := range list {
		list[i] = int16(r.Uint32())
	}
	return list
}

// testAdapt compares the versions of an adaptive filter with the plain version. The numbers can become too large for their types.
//
// Parameters:
//   - table: the versions.
//   - convert: changes a random number to a sample.
func testAdapt[T int16 | int32](t *testing.T, table *kernel.Table[func(weights []int16, samples []T, steps []int16, direction int16) int32], convert func(v int16) T) {
	for _, n := range []int{0, 1, 8, 16, 32, 33, 256, 1280} {
		steps, samples := integers(n+3, 2), make([]T, n)
		for i, v := range integers(n, 1) {
			samples[i] = convert(v)
		}
		for _, direction := range []int16{-1, 0, 1} {
			want := integers(n, 3)
			sum := adapt(want, samples, steps, direction)
			for name, f := range table.All() {
				got := integers(n, 3)
				if v := f(got, samples, steps, direction); v != sum || !slices.Equal(got, want) {
					t.Errorf("%s: the filter with %d weights and the direction %d is different", name, n, direction)
				}
			}
		}
	}
}

// TestAdapt tests the functions for the two types of samples.
func TestAdapt(t *testing.T) {
	testAdapt(t, Adapt, func(v int16) int16 { return v })
	testAdapt(t, Adapt32, func(v int16) int32 { return int32(v) * 66000 })
}

// testProduct compares the versions of a function with the plain version. The sum can become too large for its type.
//
// Parameters:
//   - table: the versions.
//   - convert: changes a random number to a coefficient or to a sample.
func testProduct[T int16 | int32, S int32 | int64](
	t *testing.T, table *kernel.Table[func(taps, samples []T) S], convert func(v int16) T,
) {
	for _, n := range []int{0, 1, 4, 7, 8, 15, 16, 31, 48, 256} {
		taps, samples := make([]T, n), make([]T, n+3)
		for i, v := range integers(n, 1) {
			taps[i] = convert(v)
		}
		for i, v := range integers(n+3, 2) {
			samples[i] = convert(v)
		}
		want := product[T, S](taps, samples)
		for name, f := range table.All() {
			if got := f(taps, samples); got != want {
				t.Errorf("%s: the sum of %d products is %d, want %d", name, n, got, want)
			}
		}
	}
}

// TestProduct tests the functions for all types of samples and sums.
func TestProduct(t *testing.T) {
	testProduct(t, Product, func(v int16) int32 { return int32(v) * 66000 })
	testProduct(t, WideProduct, func(v int16) int32 { return int32(v) * 66000 })
	testProduct(t, Product16, func(v int16) int16 { return v })
}

// testMulAddFused compares all versions of a function with the plain version. The versions can round differently.
//
// Parameters:
//   - table: the versions.
//   - tolerance: the largest difference.
func testMulAddFused[T float32 | float64](t *testing.T, table *kernel.Table[func(dst, src []T, factor T)], tolerance float64) {
	random := rand.New(rand.NewPCG(1, 2))
	for _, size := range []int{0, 1, 3, 7, 8, 9, 31, 1024} {
		src := make([]T, size)
		for i := range src {
			src[i] = T(random.Float64()*2 - 1)
		}
		want := make([]T, size)
		mulAdd(want, src, 0.3)
		mulAdd(want, src, 0.7)
		for name, f := range table.All() {
			got := make([]T, size)
			f(got, src, 0.3)
			f(got, src, 0.7)
			for i, v := range got {
				if math.Abs(float64(v-want[i])) > tolerance {
					t.Fatalf("%s: sample %d of %d is %v, want %v", name, i, size, v, want[i])
				}
			}
		}
	}
}

// TestMulAddFused tests the functions for the two sample formats.
func TestMulAddFused(t *testing.T) {
	testMulAddFused(t, MulAddFused, 1e-7)
	testMulAddFused(t, MulAddFused64, 1e-15)
}

// TestWindow makes sure that a window and an overlap keep the energy of a signal, and that the integers agree with the
// floating-point numbers.
func TestWindow(t *testing.T) {
	const n = 256
	var window [n]float32
	var fixed [n]int32
	KBDWindow(window[:], 5)
	KBDWindow(fixed[:], 5)
	for i, w := range window {
		opposite := float64(window[n-1-i])
		if sum := float64(w)*float64(w) + opposite*opposite; math.Abs(sum-1) > 1e-6 {
			t.Fatalf("the sum of the squares at %d is %g", i, sum)
		}
		if math.Abs(float64(fixed[i])/(1<<31)-float64(w)) > 1e-6 {
			t.Fatalf("the integer at %d is %d, but the number is %g", i, fixed[i], w)
		}
	}
	last, next := noise(n/2), noise(n/2 + 1)[1:]
	var integers [2][n / 2]int32
	for i := range last {
		integers[0][i], integers[1][i] = int32(last[i]*(1<<22)), int32(next[i]*(1<<22))
	}
	var want [n]float32
	var got [n]int16
	overlap(want[:], last, next, window[:])
	OverlapInt16(got[:], integers[0][:], integers[1][:], fixed[:], 8)
	for i := range got {
		if math.Abs(float64(got[i])-float64(want[i])*(1<<14)) > 1 {
			t.Fatalf("the integer sample %d is %d, not %g", i, got[i], want[i]*(1<<14))
		}
	}
}

// TestSineWindow compares the window with the sine function, and the overlap of 32-bit integers with that of floating-point
// numbers.
func TestSineWindow(t *testing.T) {
	const n = 128
	var half [n]float32
	var fixedHalf [n]int32
	SineWindow(half[:])
	SineWindow(fixedHalf[:])
	for i, w := range half {
		want := math.Sin((float64(i) + 0.5) * math.Pi / (2 * n))
		if math.Abs(float64(w)-want) > 1e-7 || math.Abs(float64(fixedHalf[i])/(1<<31)-want) > 1e-7 {
			t.Fatalf("the window at %d is %g and %d, want %g", i, w, fixedHalf[i], want)
		}
	}
	window, fixed := append(half[:], half[:]...), append(fixedHalf[:], fixedHalf[:]...)
	slices.Reverse(window[n:])
	slices.Reverse(fixed[n:])
	last, next := noise(n), noise(n + 1)[1:]
	var integers [2][n]int32
	for i := range last {
		integers[0][i], integers[1][i] = int32(last[i]*(1<<22)), int32(next[i]*(1<<22))
	}
	var want [2 * n]float32
	var got [2 * n]int32
	overlap(want[:], last, next, window)
	OverlapInt32(got[:], integers[0][:], integers[1][:], fixed)
	for i := range got {
		if math.Abs(float64(got[i])-float64(want[i])*(1<<22)) > 3 {
			t.Fatalf("the integer sample %d is %d, not %g", i, got[i], want[i]*(1<<22))
		}
	}
}

// BenchmarkKernels measures all versions.
func BenchmarkKernels(b *testing.B) {
	last, next, window, dst := noise(128), noise(129)[1:], noise(256), make([]float32, 256)
	for name, f := range Overlap.All() {
		b.Run("overlap/"+name, func(b *testing.B) {
			for b.Loop() {
				f(dst, last, next, window)
			}
		})
	}
	for name, f := range MulAdd.All() {
		b.Run("mulAdd/"+name, func(b *testing.B) {
			for b.Loop() {
				f(dst, window, 1e-9)
			}
		})
	}
	weights, samples, steps := integers(256, 1), integers(256, 2), integers(256, 3)
	for name, f := range Adapt.All() {
		b.Run("adapt/"+name, func(b *testing.B) {
			for b.Loop() {
				f(weights, samples, steps, 1)
			}
		})
	}
	for name, f := range Product16.All() {
		b.Run("product16/"+name, func(b *testing.B) {
			for b.Loop() {
				f(weights, samples)
			}
		})
	}
	large := make([]int32, len(samples))
	for name, f := range Product.All() {
		b.Run("product/"+name, func(b *testing.B) {
			for b.Loop() {
				f(large, large)
			}
		})
	}
	for name, f := range WideProduct.All() {
		for _, n := range []int{10, 32, 256} {
			b.Run(fmt.Sprintf("wideproduct/%s/%d", name, n), func(b *testing.B) {
				for b.Loop() {
					f(large[:n], large)
				}
			})
		}
	}
	for name, f := range Adapt32.All() {
		b.Run("adapt32/"+name, func(b *testing.B) {
			for b.Loop() {
				f(weights, large, steps, 1)
			}
		})
	}
}
