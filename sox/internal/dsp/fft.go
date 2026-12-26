// Copyright Takuya OOURA, 1996-2001.
//
// You may use, copy, modify and distribute this code for any
// purpose (include commercial use) and without fee.  Please
// refer to this package when you modify this code.
//
// Package home:  http://www.kurims.kyoto-u.ac.jp/~ooura/fft.html

// Ported to Go from src/fft4g.c in sox_ng 14.9.0.1. The order of the calculations is the same, thus the rounding of the
// results is the same too. The Go code keeps the positions for the bit reversal in a table.

package dsp

import (
	"math"
	"math/bits"
	"sync"

	"github.com/avsuite-go/ffmpeg/internal/libm"
)

// FFT calculates Fourier transforms of one length. More than one goroutine can use it at the same time.
type FFT struct {
	size    int
	twiddle []float64   // Cosines and sines in the order of the bit reversal.
	half    []float64   // Half cosines, to divide the spectrum of a real signal.
	swaps   [][2]uint32 // The pairs of complex numbers to swap.
}

// transforms has the FFT for each length that a program used.
var transforms sync.Map

// NewFFT returns the transforms for a length.
//
// Parameters:
//   - size: the number of real values, which must be a power of 2 and at least 2.
func NewFFT(size int) *FFT {
	if f, ok := transforms.Load(size); ok {
		return f.(*FFT)
	}
	f := &FFT{size: size, twiddle: newTwiddle(size / 4), half: newHalf(size / 4), swaps: bitReversal(size / 2)}
	saved, _ := transforms.LoadOrStore(size, f)
	return saved.(*FFT)
}

// bitReversal returns the pairs of positions that exchange their values if the bits of the positions are reversed.
//
// Parameters:
//   - n: the number of positions, a power of 2.
func bitReversal(n int) [][2]uint32 {
	var swaps [][2]uint32
	shift := 33 - bits.Len(uint(n))
	for i := range uint32(n) {
		if j := bits.Reverse32(i) >> shift; i < j {
			swaps = append(swaps, [2]uint32{i, j})
		}
	}
	return swaps
}

// newTwiddle makes the table of the factors.
//
// Parameters:
//   - n: the number of values.
func newTwiddle(n int) []float64 {
	w := make([]float64, n)
	if n <= 2 {
		return w
	}
	half := n / 2
	delta := math.Pi / 4 / float64(half)
	w[0] = 1
	w[half] = libm.Cos(delta * float64(half))
	w[half+1] = w[half]
	for j := 2; j < half; j += 2 {
		x, y := libm.Cos(delta*float64(j)), libm.Sin(delta*float64(j))
		w[j], w[j+1] = x, y
		w[n-j], w[n-j+1] = y, x
	}
	reorder(w, bitReversal(half))
	return w
}

// newHalf makes the table for the spectrum of a real signal.
//
// Parameters:
//   - n: the number of values.
func newHalf(n int) []float64 {
	c := make([]float64, n)
	if n <= 1 {
		return c
	}
	half := n / 2
	delta := math.Pi / 4 / float64(half)
	c[0] = libm.Cos(delta * float64(half))
	c[half] = .5 * c[0]
	for j := 1; j < half; j++ {
		c[j] = .5 * libm.Cos(delta*float64(j))
		c[n-j] = .5 * libm.Sin(delta*float64(j))
	}
	return c
}

// reorder swaps complex numbers.
//
// Parameters:
//   - a: the numbers.
//   - swaps: the pairs of positions.
func reorder(a []float64, swaps [][2]uint32) {
	for _, s := range swaps {
		x, y := a[2*s[0]:][:2], a[2*s[1]:][:2]
		x[0], x[1], y[0], y[1] = y[0], y[1], x[0], x[1]
	}
}

// Real replaces a real signal by its spectrum. The result has the real and the imaginary part of each frequency from 0 to
// just below the half of the sample rate. The imaginary part of frequency 0 is always zero, thus its place contains the
// real part of the last frequency. The imaginary parts have the opposite sign of the usual definition.
//
// Parameters:
//   - a: the signal.
func (f *FFT) Real(a []float64) {
	a = a[:f.size]
	if f.size >= 4 {
		f.Complex(a)
	}
	if f.size > 4 {
		f.separate(a, 1)
	}
	a[0], a[1] = a[0]+a[1], a[0]-a[1]
}

// InverseReal is the opposite of [FFT.Real]. The level of the result is too high by the factor size / 2.
//
// Parameters:
//   - a: the spectrum.
func (f *FFT) InverseReal(a []float64) {
	a = a[:f.size]
	a[1] = float64(.5 * (a[0] - a[1]))
	a[0] -= a[1]
	switch {
	case f.size > 4:
		f.separate(a, -1)
		conjugate(a)
		reorder(a, f.swaps)
		f.passes(a)
		conjugate(a)
	case f.size == 4:
		f.passes(a)
	}
}

// Complex transforms complex numbers. Their number is the half of the size. The exponents have a positive sign.
//
// Parameters:
//   - a: the real and the imaginary part of each number.
func (f *FFT) Complex(a []float64) {
	a = a[:f.size]
	if f.size > 4 {
		reorder(a, f.swaps)
	}
	f.passes(a)
}

// InverseComplex is the same as [FFT.Complex], but the exponents have a negative sign.
//
// Parameters: refer to Complex.
func (f *FFT) InverseComplex(a []float64) {
	conjugate(a[:f.size])
	f.Complex(a)
	conjugate(a[:f.size])
}

// conjugate changes the sign of the imaginary parts.
//
// Parameters:
//   - a: the complex numbers.
func conjugate(a []float64) {
	for i := 1; i < len(a); i += 2 {
		a[i] = -a[i]
	}
}

// separate changes the spectrum of pairs of real values to the spectrum of the values, or the opposite.
//
// Parameters:
//   - a: the spectrum.
//   - sign: 1, or -1 for the opposite.
func (f *FFT) separate(a []float64, sign float64) {
	c := f.half
	for j := 2; j < f.size/2; j += 2 {
		k := f.size - j
		x, y := a[j:][:2], a[k:][:2]
		wr, wi := .5-c[len(c)-j/2], sign*c[j/2]
		dr, di := x[0]-y[0], x[1]+y[1]
		r := float64(wr*dr) - float64(wi*di)
		i := float64(wr*di) + float64(wi*dr)
		x[0] -= r
		x[1] -= i
		y[0] += r
		y[1] -= i
	}
}

// passes does the steps of the transform on numbers in the order of the bit reversal.
//
// Parameters:
//   - a: the complex numbers.
func (f *FFT) passes(a []float64) {
	l := 2 // The number of values in each fourth part of a block.
	for ; 4*l < len(a); l *= 4 {
		plainBlock(a[:4*l], l)
		eighthBlock(a[4*l:][:4*l], l, f.twiddle[2])
		for b := 2; b*4*l < len(a); b++ {
			second := complex(f.twiddle[b&^1], f.twiddle[b|1])
			if b&1 == 1 {
				second = complex(-imag(second), real(second))
			}
			turnedBlock(a[b*4*l:][:4*l], l, complex(f.twiddle[2*b], f.twiddle[2*b+1]), second)
		}
	}
	if 4*l == len(a) {
		plainBlock(a, l)
		return
	}
	low, high := a[:l], a[l:][:l]
	for i, y := range high {
		x := low[i]
		low[i], high[i] = x+y, x-y
	}
}

// quarters divides a block into four parts.
//
// Parameters:
//   - a: the block.
//   - l: the length of each part.
func quarters(a []float64, l int) (a0, a1, a2, a3 []float64) {
	return a[:l], a[l:][:l], a[2*l:][:l], a[3*l:][:l]
}

// plainBlock joins four transforms without a rotation.
//
// Parameters: refer to quarters.
func plainBlock(a []float64, l int) {
	a0, a1, a2, a3 := quarters(a, l)
	for j := 0; j+1 < len(a0) && j+1 < len(a1) && j+1 < len(a2) && j+1 < len(a3); j += 2 {
		x0r, x0i := a0[j]+a1[j], a0[j+1]+a1[j+1]
		x1r, x1i := a0[j]-a1[j], a0[j+1]-a1[j+1]
		x2r, x2i := a2[j]+a3[j], a2[j+1]+a3[j+1]
		x3r, x3i := a2[j]-a3[j], a2[j+1]-a3[j+1]
		a0[j], a0[j+1] = x0r+x2r, x0i+x2i
		a2[j], a2[j+1] = x0r-x2r, x0i-x2i
		a1[j], a1[j+1] = x1r-x3i, x1i+x3r
		a3[j], a3[j+1] = x1r+x3i, x1i-x3r
	}
}

// eighthBlock joins four transforms with rotations by multiples of one eighth of a turn.
//
// Parameters:
//   - a, l: refer to quarters.
//   - w: the cosine of one eighth of a turn.
func eighthBlock(a []float64, l int, w float64) {
	a0, a1, a2, a3 := quarters(a, l)
	for j := 0; j+1 < len(a0) && j+1 < len(a1) && j+1 < len(a2) && j+1 < len(a3); j += 2 {
		x0r, x0i := a0[j]+a1[j], a0[j+1]+a1[j+1]
		x1r, x1i := a0[j]-a1[j], a0[j+1]-a1[j+1]
		x2r, x2i := a2[j]+a3[j], a2[j+1]+a3[j+1]
		x3r, x3i := a2[j]-a3[j], a2[j+1]-a3[j+1]
		a0[j], a0[j+1] = x0r+x2r, x0i+x2i
		a2[j], a2[j+1] = x2i-x0i, x0r-x2r
		x0r, x0i = x1r-x3i, x1i+x3r
		a1[j], a1[j+1] = w*(x0r-x0i), w*(x0r+x0i)
		x0r, x0i = x3i+x1r, x3r-x1i
		a3[j], a3[j+1] = w*(x0i-x0r), w*(x0i+x0r)
	}
}

// turnedBlock joins four transforms with other rotations.
//
// Parameters:
//   - a, l: refer to quarters.
//   - w1, w2: the first and the second power of the rotation.
func turnedBlock(a []float64, l int, w1, w2 complex128) {
	w1r, w1i, w2r, w2i := real(w1), imag(w1), real(w2), imag(w2)
	w3r := w1r - float64(2*w2i*w1i)
	w3i := float64(2*w2i*w1r) - w1i
	a0, a1, a2, a3 := quarters(a, l)
	for j := 0; j+1 < len(a0) && j+1 < len(a1) && j+1 < len(a2) && j+1 < len(a3); j += 2 {
		x0r, x0i := a0[j]+a1[j], a0[j+1]+a1[j+1]
		x1r, x1i := a0[j]-a1[j], a0[j+1]-a1[j+1]
		x2r, x2i := a2[j]+a3[j], a2[j+1]+a3[j+1]
		x3r, x3i := a2[j]-a3[j], a2[j+1]-a3[j+1]
		a0[j], a0[j+1] = x0r+x2r, x0i+x2i
		x0r -= x2r
		x0i -= x2i
		a2[j], a2[j+1] = float64(w2r*x0r)-float64(w2i*x0i), float64(w2r*x0i)+float64(w2i*x0r)
		x0r, x0i = x1r-x3i, x1i+x3r
		a1[j], a1[j+1] = float64(w1r*x0r)-float64(w1i*x0i), float64(w1r*x0i)+float64(w1i*x0r)
		x0r, x0i = x1r+x3i, x1i-x3r
		a3[j], a3[j+1] = float64(w3r*x0r)-float64(w3i*x0i), float64(w3r*x0i)+float64(w3i*x0r)
	}
}
