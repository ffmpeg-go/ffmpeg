// Copyright (c) Lynne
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

// Ported to Go from libavutil/tx_template.c and libavutil/tx_priv.h in FFmpeg 9.1.

package tx

import (
	"math"
	"sync"

	"github.com/avsuite-go/ffmpeg/internal/kernel"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

const half = 1 << 30 // One half of the last bit of a product of fixed-point numbers.

// isFixed tells if T is the type of fixed-point numbers.
func isFixed[T Sample]() bool {
	v := T(1)
	return v/2 == 0
}

// isDouble tells if T is float64.
func isDouble[T Sample]() bool {
	v := T(1)
	return float64(v/3) == 1.0/3
}

// convert returns a number of the type T. A fixed-point number has 31 bits after the point.
//
// Parameters:
//   - x: the number.
func convert[T Sample](x float64) T {
	if !isFixed[T]() {
		return T(x)
	}
	// FFmpeg uses single precision here, also for fixed-point numbers.
	v := math.RoundToEven(float64(float32(x * (1 << 31))))
	return T(min(max(v, math.MinInt32), math.MaxInt32))
}

// toDouble is the opposite of [convert].
//
// Parameters:
//   - x: the number.
func toDouble[T Sample](x T) float64 {
	if isFixed[T]() {
		return float64(x) / (1 << 31)
	}
	return float64(x)
}

// round converts a product of fixed-point numbers.
//
// Parameters:
//   - v: the product, with 62 bits after the point.
func round[T Sample](v int64) T { return T(int32((v + half) >> 31)) }

// mul returns a*b.
//
// Parameters:
//   - a, b: the factors.
func mul[T Sample](a, b T) T {
	if isFixed[T]() {
		return round[T](int64(a) * int64(b))
	}
	return T(a * b)
}

// mul2 returns a*x + b*y. It rounds a fixed-point number only one time.
//
// Parameters:
//   - a, x, b, y: the factors.
func mul2[T Sample](a, x, b, y T) T {
	if isFixed[T]() {
		return round[T](int64(a)*int64(x) + int64(b)*int64(y))
	}
	return T(a*x) + T(b*y)
}

// mul3 returns a*x + b*y + c*z. It rounds a fixed-point number only one time.
//
// Parameters:
//   - a, x, b, y, c, z: the factors.
func mul3[T Sample](a, x, b, y, c, z T) T {
	if isFixed[T]() {
		return round[T](int64(a)*int64(x) + int64(b)*int64(y) + int64(c)*int64(z))
	}
	return T(a*x) + T(b*y) + T(c*z)
}

// times returns the product of two complex numbers. The function is too large to be a part of its callers. Use the
// functions timesFixed and timesReal in loops that must be fast.
//
// Parameters:
//   - b: the second factor.
func (a Complex[T]) times(b Complex[T]) Complex[T] {
	if isFixed[T]() {
		return a.timesFixed(b)
	}
	return a.timesReal(b)
}

// timesFixed returns the product of two complex numbers with fixed-point parts.
//
// Parameters:
//   - b: the second factor.
func (a Complex[T]) timesFixed(b Complex[T]) Complex[T] {
	return Complex[T]{
		round[T](int64(b.Re)*int64(a.Re) - int64(b.Im)*int64(a.Im)),
		round[T](int64(b.Im)*int64(a.Re) + int64(b.Re)*int64(a.Im)),
	}
}

// timesReal returns the product of two complex numbers with floating-point parts.
//
// Parameters:
//   - b: the second factor.
func (a Complex[T]) timesReal(b Complex[T]) Complex[T] {
	return Complex[T]{T(a.Re*b.Re) - T(a.Im*b.Im), T(a.Re*b.Im) + T(a.Im*b.Re)}
}

// conjugate returns the number with the opposite sign of the imaginary part.
func (a Complex[T]) conjugate() Complex[T] { return Complex[T]{a.Re, -a.Im} }

// swapped returns the number with the real and the imaginary part in the opposite order.
func (a Complex[T]) swapped() Complex[T] { return Complex[T]{a.Im, a.Re} }

// plus returns the sum of two complex numbers.
//
// Parameters:
//   - b: the second number.
func (a Complex[T]) plus(b Complex[T]) Complex[T] { return Complex[T]{a.Re + b.Re, a.Im + b.Im} }

// minus returns the difference of two complex numbers.
//
// Parameters:
//   - b: the second number.
func (a Complex[T]) minus(b Complex[T]) Complex[T] { return Complex[T]{a.Re - b.Re, a.Im - b.Im} }

// scaled returns a complex number multiplied by a real number.
//
// Parameters:
//   - x: the real number.
func (a Complex[T]) scaled(x T) Complex[T] { return Complex[T]{mul(a.Re, x), mul(a.Im, x)} }

// tables contains the factors and the codelets for one type of numbers.
type tables[T Sample] struct {
	cosines  [largestExponent + 1][]T // cos(2*pi*i/n) for a quarter of the circle. The index is the exponent of n.
	once     [largestExponent + 1]sync.Once
	five     [4]T // cos(72°), cos(36°), sin(72°), sin(36°)
	three    [2]T // cos(30°), cos(60°)
	seven    [3]Complex[T]
	nine     [4]Complex[T]
	codelets []*codelet[T]
	ready    sync.Once
	kernels  kernels[T]
}

// kernels contains the functions that use most of the time.
type kernels[T Sample] struct {
	fft         *kernel.Table[func(dst, src []Complex[T], tab *tables[T])]
	rotate      *kernel.Table[func(z, w []Complex[T])]
	unfold      *kernel.Table[func(z, w []Complex[T], inverse bool)]
	separate    *kernel.Table[func(data []Complex[T], factors []T)]
	addProducts *kernel.Table[func(sum, a, b []Complex[T])]
}

// newKernels makes the tables of the functions that use most of the time.
func newKernels[T Sample]() kernels[T] {
	return kernels[T]{
		kernel.New(splitRadixFFT[T]), kernel.New(rotate[T]), kernel.New(unfold[T]), kernel.New(separate[T]), kernel.New(addProducts[T]),
	}
}

var (
	floatTables  = tables[float32]{kernels: newKernels[float32]()}
	doubleTables = tables[float64]{kernels: newKernels[float64]()}
	fixedTables  = tables[int32]{kernels: newKernels[int32]()}
)

// tablesOf returns the tables for a type of numbers.
func tablesOf[T Sample]() *tables[T] {
	for _, t := range [...]any{&floatTables, &doubleTables, &fixedTables} {
		if t, ok := t.(*tables[T]); ok {
			t.ready.Do(t.make)
			return t
		}
	}
	return nil
}

// make calculates the factors of the transforms with odd lengths, and makes the list of codelets.
func (t *tables[T]) make() {
	circle := func(part, n float64) Complex[T] {
		return Complex[T]{convert[T](libm.Cos(part * math.Pi / n)), convert[T](libm.Sin(part * math.Pi / n))}
	}
	a, b := circle(2, 5), circle(2, 10)
	t.five = [4]T{a.Re, b.Re, a.Im, b.Im}
	t.three = [2]T{circle(2, 12).Re, circle(2, 6).Re}
	a, b, c := circle(2, 7), circle(2, 28), circle(2, 14)
	t.seven = [3]Complex[T]{a, {b.Im, b.Re}, c}
	t.nine = [4]Complex[T]{circle(2, 3), circle(2, 9), circle(2, 36)}
	t.nine[3] = Complex[T]{t.nine[1].Re + t.nine[2].Im, t.nine[1].Im - t.nine[2].Re}
	t.codelets = append([]*codelet[T]{oneNumber[T]()}, fftCodelets[T]()...)
	t.codelets = append(t.codelets, mdctCodelets[T]()...)
	t.codelets = append(t.codelets, realCodelets[T]()...)
}

// cos returns the table for a split-radix step. It has n/4+1 numbers.
//
// Parameters:
//   - exponent: the exponent of the length n.
func (t *tables[T]) cos(exponent int) []T {
	t.once[exponent].Do(func() {
		n := 1 << exponent
		table := make([]T, n/4+1)
		frequency := 2 * math.Pi / float64(n)
		for i := range n / 4 {
			table[i] = convert[T](libm.Cos(float64(i) * frequency))
		}
		t.cosines[exponent] = table
	})
	return t.cosines[exponent]
}
