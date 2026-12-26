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

package dsp

import (
	"math"
	"math/cmplx"
	"math/rand/v2"
	"slices"
	"testing"
)

// direct calculates a transform from its definition.
//
// Parameters:
//   - x: the values.
//   - sign: the sign of the exponents.
func direct(x []complex128, sign float64) []complex128 {
	n := len(x)
	y := make([]complex128, n)
	for k := range y {
		for j, v := range x {
			y[k] += v * cmplx.Rect(1, sign*2*math.Pi*float64(j*k%n)/float64(n))
		}
	}
	return y
}

// near stops the test if two numbers are different.
//
// Parameters:
//   - t: the current test.
//   - got, want: the numbers.
func near(t *testing.T, got, want complex128) {
	t.Helper()
	if cmplx.Abs(got-want) > 1e-10 {
		t.Fatalf("got %v, want %v", got, want)
	}
}

// TestFFT compares the transforms with the definition.
func TestFFT(t *testing.T) {
	random := rand.New(rand.NewPCG(1, 2))
	for size := 4; size <= 1024; size *= 2 {
		a := make([]float64, size)
		for i := range a {
			a[i] = random.Float64()*2 - 1
		}
		values, real := make([]complex128, size/2), make([]complex128, size)
		for i := range values {
			values[i] = complex(a[2*i], a[2*i+1])
		}
		for i := range real {
			real[i] = complex(a[i], 0)
		}
		f := NewFFT(size)

		b := slices.Clone(a)
		f.Complex(b)
		for i, want := range direct(values, 1) {
			near(t, complex(b[2*i], b[2*i+1]), want)
		}
		f.InverseComplex(b)
		for i := range b {
			near(t, complex(b[i]/float64(size/2), 0), real[i])
		}

		copy(b, a)
		f.Real(b)
		want := direct(real, 1)
		near(t, complex(b[0], b[1]), complex(realPart(want[0]), realPart(want[size/2])))
		for i := 1; i < size/2; i++ {
			near(t, complex(b[2*i], b[2*i+1]), want[i])
		}
		f.InverseReal(b)
		for i := range b {
			near(t, complex(b[i]/float64(size/2), 0), real[i])
		}
	}
}

// realPart returns the real part of a number.
//
// Parameters:
//   - v: the number.
func realPart(v complex128) float64 { return real(v) }

// BenchmarkFFT measures a transform and its opposite.
func BenchmarkFFT(b *testing.B) {
	const size = 8192
	a := make([]float64, size)
	a[1] = 1
	f := NewFFT(size)
	b.SetBytes(size * 8)
	for b.Loop() {
		f.Real(a)
		f.InverseReal(a)
		for i := range a {
			a[i] *= 2. / size
		}
	}
}

// TestPowerMeter compares the power with the sum for each frequency.
func TestPowerMeter(t *testing.T) {
	for _, n := range []int{4, 5, 31, 64, 548} {
		signal := make([]float64, n)
		for i := range signal {
			signal[i] = math.Sin(float64(i*i)) + .3
		}
		got := make([]float64, n/2+1)
		NewPowerMeter(n).Add(got, signal)
		for k, v := range got {
			var re, im float64
			for i, x := range signal {
				sin, cos := math.Sincos(2 * math.Pi * float64(k*i%n) / float64(n))
				re, im = re+x*cos, im+x*sin
			}
			if want := re*re + im*im; math.Abs(v-want) > 1e-10*float64(n) {
				t.Errorf("%d samples, frequency %d: got %g, want %g", n, k, v, want)
			}
		}
	}
}

// BenchmarkPowerMeter measures the length that the effect "spectrogram" uses for stereo sounds.
func BenchmarkPowerMeter(b *testing.B) {
	m, power, signal := NewPowerMeter(548), make([]float64, 275), make([]float64, 548)
	for b.Loop() {
		m.Add(power, signal)
	}
}
