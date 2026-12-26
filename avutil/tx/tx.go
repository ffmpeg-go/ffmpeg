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

// Ported to Go from libavutil/tx.h in FFmpeg 9.1.

// Package tx contains the transforms between time and frequency: the discrete Fourier transform (FFT), the modified
// discrete cosine transform (MDCT), the transform of real numbers (RDFT), and the cosine and sine transforms.
//
// The numbers are float32, float64 or int32. The type int32 is for fixed-point numbers with 31 bits after the point.
// For float32 and int32, the results are the same as those of the C code of FFmpeg, bit for bit.
package tx

import (
	"fmt"
	"unsafe"
)

// Sample is a type of number that the transforms can use.
type Sample interface{ float32 | float64 | int32 }

// Complex is a complex number.
type Complex[T Sample] struct{ Re, Im T }

// Kind is the type of a transform.
type Kind int

// These are the types of transforms. The length n is the parameter of [New].
const (
	// FFT is a transform of n complex numbers. It does not use the scale.
	FFT Kind = iota
	// MDCT makes n coefficients from 2*n samples. The inverse transform makes n samples from n coefficients. These are
	// the samples from the middle, because the other samples are symmetrical to them.
	MDCT
	// RDFT makes n/2+1 complex numbers from n real numbers. The inverse transform changes its input.
	RDFT
	// DCT is a cosine transform of n real numbers: DCT-II, or DCT-III for the inverse transform. It changes its input.
	// The output of DCT-II and the input of DCT-III must have space for two more numbers. For DCT-III, n is only a half
	// of the quantity of numbers.
	DCT
	// DCTI is the cosine transform DCT-I.
	DCTI
	// DSTI is the sine transform DST-I.
	DSTI

	anyKind Kind = -1
)

// Flags are the options of a transform.
type Flags uint

// These are the options that a caller can use.
const (
	// InPlace permits the input and the output to be the same memory.
	InPlace Flags = 1 << iota
	// FullInverse makes all 2*n samples of an inverse MDCT.
	FullInverse
	// RealToReal gives only the real parts of an RDFT.
	RealToReal
	// RealToImaginary gives only the imaginary parts of an RDFT.
	RealToImaginary

	outOfPlace  // The input and the output can be different memory.
	preshuffle  // The input is in the order of the lookup table.
	inverseOnly // The function is only for the inverse transform.
	forwardOnly // The function is only for the forward transform.
)

// Transform is a transform with a fixed type and length. Do not use it in two goroutines at the same time.
type Transform[T Sample] struct{ context *context[T] }

// New makes a transform.
//
// Parameters:
//   - kind: the type of the transform.
//   - n: the length. An MDCT must have an even length.
//   - inverse: true for the inverse transform.
//   - scale: the factor for the output. The function ignores it for an FFT.
//   - flags: the options, or 0.
func New[T Sample](kind Kind, n int, inverse bool, scale float64, flags Flags) (*Transform[T], error) {
	if n <= 0 || kind == MDCT && n%2 != 0 {
		return nil, fmt.Errorf("the length of a transform cannot be %d", n)
	}
	if flags&InPlace == 0 {
		flags |= outOfPlace
	}
	if !isDouble[T]() {
		scale = float64(float32(scale))
	}
	var root context[T]
	if err := root.addSub(kind, flags, anyDirection, n, inverse, scale); err != nil {
		return nil, err
	}
	return &Transform[T]{root.subs[0]}, nil
}

// Complex calculates an FFT.
//
// Parameters:
//   - dst: the output.
//   - src: the input.
//   - stride: the distance between two numbers of the output.
func (t *Transform[T]) Complex(dst, src []Complex[T], stride int) {
	t.context.transform(dst, src, stride)
}

// Real calculates a transform of real numbers. For an RDFT, two numbers of the output are one complex number.
//
// Parameters:
//   - dst: the output.
//   - src: the input.
//   - stride: the distance between two coefficients of an MDCT, which are the output of the forward transform and
//     the input of the inverse transform. The other transforms must have the value 1.
func (t *Transform[T]) Real(dst, src []T, stride int) { t.context.transformReal(dst, src, stride) }

// ToComplex returns the same memory as complex numbers.
//
// Parameters:
//   - s: the real numbers. Each pair contains the two parts of a complex number.
func ToComplex[T Sample](s []T) []Complex[T] {
	if len(s) < 2 {
		return nil
	}
	return unsafe.Slice((*Complex[T])(unsafe.Pointer(&s[0])), len(s)/2)
}

// FromComplex returns the same memory as real numbers. It is the opposite of [ToComplex].
//
// Parameters:
//   - s: the complex numbers.
func FromComplex[T Sample](s []Complex[T]) []T {
	if len(s) == 0 {
		return nil
	}
	return unsafe.Slice(&s[0].Re, 2*len(s))
}
