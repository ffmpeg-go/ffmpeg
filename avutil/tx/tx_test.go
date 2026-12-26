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

package tx

import (
	_ "embed"
	"fmt"
	"math"
	"math/cmplx"
	"math/rand/v2"
	"strings"
	"testing"
)

// checksums contains the checksums of the output of FFmpeg without assembly code, for the input of [testInput].
//
// FFmpeg gives a different result for an inverse or in-place transform of nine fixed-point numbers, because it reads a
// number after it changed that number. The file does not contain these transforms.
//
//go:embed testdata/checksums.txt
var checksums string

// variation is one type of transform in a test.
type variation struct {
	kind    Kind
	n       int
	inverse bool
	flags   Flags
	scale   float64
}

// testInput returns the input of a transform. The function for the checksums of FFmpeg makes the same numbers.
//
// Parameters:
//   - v: the transform.
func testInput[T Sample](v variation) []T {
	seed, scale := uint32(v.n*7+int(v.kind)), int32(16)
	if v.kind == MDCT && !v.inverse {
		scale = 64
	}
	s := make([]T, 4*v.n+32)
	for i := range s {
		seed = seed*1664525 + 1013904223
		x := int32(seed>>8&0xffff) - 32768
		if isFixed[T]() {
			s[i] = T(x * scale)
		} else {
			s[i] = T(float64(x) / 32768)
		}
	}
	return s
}

// run calculates a transform of the numbers from [testInput].
//
// Parameters:
//   - t: the test.
//   - v: the transform.
//   - src: the input.
func run[T Sample](t testing.TB, v variation, src []T) []T {
	t.Helper()
	transform, err := New[T](v.kind, v.n, v.inverse, v.scale, v.flags)
	if err != nil {
		t.Fatalf("%+v: %v", v, err)
	}
	dst := make([]T, len(src))
	if v.flags&InPlace != 0 {
		dst = src
	}
	if v.kind == FFT {
		transform.Complex(ToComplex(dst), ToComplex(src), 1)
	} else {
		transform.Real(dst, src, 1)
	}
	return dst
}

// checksum returns the checksum of the output of a transform.
//
// Parameters:
//   - t: the test.
//   - v: the transform.
func checksum[T Sample](t *testing.T, v variation) uint32 {
	sum := uint32(2166136261)
	for _, x := range run(t, v, testInput[T](v)) {
		bits := uint32(int32(x))
		if !isFixed[T]() {
			bits = math.Float32bits(float32(x) + 0) // The sum has no negative zero.
		}
		sum = (sum ^ bits) * 16777619
	}
	return sum
}

// TestChecksums compares the transforms with FFmpeg.
func TestChecksums(t *testing.T) {
	kinds := map[string]Kind{"FFT": FFT, "MDCT": MDCT, "RDFT": RDFT, "DCT": DCT, "DCTI": DCTI, "DSTI": DSTI}
	for line := range strings.Lines(checksums) {
		var kind, format string
		var n, inverse, flag int
		var want uint32
		if _, err := fmt.Sscanf(line, "%s %s n=%d inv=%d fl=%d %x", &kind, &format, &n, &inverse, &flag, &want); err != nil {
			t.Fatal(err)
		}
		v := variation{kind: kinds[kind], n: n, inverse: inverse == 1, scale: 1}
		if v.kind == MDCT || v.kind == DCT || v.kind == DSTI {
			v.scale = float64(float32(0.37))
		}
		if n%3 == 0 {
			v.scale = -v.scale
		}
		if flag > 0 {
			v.flags = map[Kind][]Flags{FFT: {InPlace}, MDCT: {FullInverse}, RDFT: {RealToReal, RealToImaginary}}[v.kind][flag-1]
		}
		got := uint32(0)
		if format == "float" {
			got = checksum[float32](t, v)
		} else {
			got = checksum[int32](t, v)
		}
		if got != want {
			t.Errorf("%s: %08x", strings.TrimSpace(line), got)
		}
	}
}

// near fails the test if a number is not almost equal to the correct number.
//
// Parameters:
//   - t: the test.
//   - v: the transform.
//   - i: the index of the number.
//   - got, want: the numbers.
func near(t *testing.T, v variation, i int, got, want float64) {
	t.Helper()
	if math.Abs(got-want) > 1e-10 {
		t.Errorf("%+v: number %d is %v, not %v", v, i, got, want)
	}
}

// TestDefinition compares the FFT and the MDCT with their definitions. The port has the same output as FFmpeg for all
// lengths, but FFmpeg is not correct for some lengths of the MDCT, for example 140. The test does not use these lengths.
func TestDefinition(t *testing.T) {
	for _, n := range []int{2, 3, 4, 7, 9, 11, 15, 16, 24, 45, 56, 60, 64, 120} {
		for _, inverse := range []bool{false, true} {
			v := variation{kind: FFT, n: n, inverse: inverse, scale: 1}
			sign := -2 * math.Pi / float64(n)
			if inverse {
				sign = -sign
			}
			src := testInput[float64](v)
			got := run(t, v, src)
			for i := range n {
				var sum complex128
				for j, x := range ToComplex(src)[:n] {
					sum += complex(x.Re, x.Im) * cmplx.Rect(1, sign*float64(i*j%n))
				}
				near(t, v, i, got[2*i], real(sum))
				near(t, v, i, got[2*i+1], imag(sum))
			}
			if n%2 != 0 {
				continue // These lengths of the MDCT are not correct in FFmpeg.
			}
			v.kind, v.n = MDCT, 2*n
			src = testInput[float64](v)
			if got = run(t, v, src); inverse {
				got = got[:v.n]
			}
			angle := func(sample, k int) float64 {
				return math.Cos(math.Pi / float64(4*v.n) * float64((2*sample+1+v.n)*(2*k+1)))
			}
			for i, x := range got[:v.n] {
				sum := 0.0
				if inverse { // The output is the half of the samples in the middle.
					for k, c := range src[:v.n] {
						sum -= c * angle(i+n, k)
					}
				} else {
					for j, c := range src[:2*v.n] {
						sum += c * angle(j, i)
					}
				}
				near(t, v, i, x, sum)
			}
		}
	}
}

// TestInverse calculates a transform and then its inverse. The result must be proportional to the input.
func TestInverse(t *testing.T) {
	for _, n := range []int{4, 8, 12, 16, 32, 60, 128} {
		for kind, scale := range map[Kind]float64{RDFT: float64(n), DCT: float64(2 * n)} {
			v := variation{kind: kind, n: n, scale: 1}
			src := testInput[float64](v)[:n]
			spectrum := run(t, v, append(append([]float64{}, src...), 0, 0, 0, 0))
			if v.inverse = true; kind == DCT {
				v.n /= 2
			}
			for i, x := range run(t, v, spectrum)[:n] {
				near(t, v, i, x, src[i]*scale)
			}
		}
	}
}

// TestErrors makes transforms that are not possible.
func TestErrors(t *testing.T) {
	for _, v := range []variation{{kind: FFT}, {kind: FFT, n: -4}, {kind: MDCT, n: 7}, {kind: DSTI + 1, n: 8}} {
		if _, err := New[float32](v.kind, v.n, false, 1, v.flags); err == nil {
			t.Errorf("%+v: no error", v)
		}
	}
}

// noise returns random numbers. Fixed-point numbers can have all values.
//
// Parameters:
//   - r: the source of the numbers.
//   - n: the quantity of complex numbers.
func noise[T Sample](r *rand.Rand, n int) []Complex[T] {
	s := make([]T, 2*n)
	for i := range s {
		if isFixed[T]() {
			s[i] = T(int32(r.Uint32()))
		} else {
			s[i] = T(r.Float32()*2 - 1)
		}
	}
	return ToComplex(s)
}

// testKernels compares all versions of the kernels.
func testKernels[T Sample](t *testing.T) {
	tab, r := tablesOf[T](), rand.New(rand.NewPCG(1, 2))
	same := func(name string, n int, got, want []Complex[T]) {
		for i := range want {
			if got[i] != want[i] {
				t.Errorf("%s, length %d: number %d is %v, not %v", name, n, i, got[i], want[i])
				return
			}
		}
	}
	clone := func(s []Complex[T]) []Complex[T] { return append([]Complex[T]{}, s...) }
	for n := 1; n <= 4096; n *= 2 {
		src, want := noise[T](r, n), make([]Complex[T], n)
		splitRadixFFT(want, src, tab)
		for name, f := range tab.kernels.fft.All() {
			got := make([]Complex[T], n)
			f(got, src, tab)
			same("fft "+name, n, got, want)
			got = clone(src)
			f(got, got, tab)
			same("fft in place "+name, n, got, want)
		}
	}
	for n := range 40 {
		src, w := noise[T](r, n), noise[T](r, n)
		want := clone(src)
		rotate(want, w)
		for name, f := range tab.kernels.rotate.All() {
			got := clone(src)
			f(got, w)
			same("rotate "+name, n, got, want)
		}
		want = clone(src)
		addProducts(want, w, src)
		for name, f := range tab.kernels.addProducts.All() {
			got := clone(src)
			f(got, w, src)
			same("addProducts "+name, n, got, want)
		}
		if n > 1 && n%2 == 0 {
			factors := FromComplex(noise[T](r, 4+n/2))
			want := clone(src)
			separate(want, factors)
			for name, f := range tab.kernels.separate.All() {
				got := clone(src)
				f(got, factors)
				same("separate "+name, n, got, want)
			}
		}
		for _, inverse := range []bool{false, true} {
			want := clone(src)
			unfold(want, w, inverse)
			for name, f := range tab.kernels.unfold.All() {
				got := clone(src)
				f(got, w, inverse)
				same(fmt.Sprintf("unfold %s %v", name, inverse), n, got, want)
			}
		}
	}
}

// TestKernels compares the vector versions of the kernels with the plain versions.
func TestKernels(t *testing.T) {
	t.Run("float32", testKernels[float32])
	t.Run("float64", testKernels[float64])
	t.Run("int32", testKernels[int32])
}

// benchmark measures one transform for each length.
//
// Parameters:
//   - b: the benchmark.
//   - v: the transform.
func benchmark[T Sample](b *testing.B, v variation) {
	for _, v.n = range []int{64, 256, 960, 1024} {
		b.Run(fmt.Sprintf("%T/%d", T(0), v.n), func(b *testing.B) {
			transform, err := New[T](v.kind, v.n, v.inverse, 1, 0)
			if err != nil {
				b.Fatal(err)
			}
			src := testInput[T](v)
			dst := make([]T, len(src))
			for b.Loop() {
				if v.kind == FFT {
					transform.Complex(ToComplex(dst), ToComplex(src), 1)
				} else {
					transform.Real(dst, src, 1)
				}
			}
		})
	}
}

// BenchmarkFFT measures the FFT.
func BenchmarkFFT(b *testing.B) {
	benchmark[float32](b, variation{kind: FFT})
	benchmark[int32](b, variation{kind: FFT})
}

// BenchmarkMDCT measures the MDCT.
func BenchmarkMDCT(b *testing.B) {
	benchmark[float32](b, variation{kind: MDCT})
	benchmark[int32](b, variation{kind: MDCT})
}

// BenchmarkInverseMDCT measures the inverse MDCT.
func BenchmarkInverseMDCT(b *testing.B) {
	benchmark[float32](b, variation{kind: MDCT, inverse: true})
	benchmark[int32](b, variation{kind: MDCT, inverse: true})
}
