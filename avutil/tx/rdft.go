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

// Ported to Go from libavutil/tx_template.c in FFmpeg 9.1.

package tx

import (
	"math"

	"github.com/avsuite-go/ffmpeg/internal/libm"
)

// realCodelets returns the codelets for the RDFT and for the cosine and sine transforms.
func realCodelets[T Sample]() []*codelet[T] {
	entry := func(kind Kind, flags Flags, factor, needed int, init func(*context[T], *request) error,
		transform func(*context[T], []T, []T, int)) *codelet[T] {
		return &codelet[T]{
			kind: kind, flags: outOfPlace | InPlace | flags, factors: []int{factor, anyFactor}, needed: needed,
			minN: factor, maxN: unlimited, init: init, real: transform,
		}
	}
	return []*codelet[T]{
		entry(RDFT, forwardOnly, 4, 2, initRDFT[T], (*context[T]).rdft),
		entry(RDFT, forwardOnly|RealToReal, 4, 2, initRDFT[T], (*context[T]).realPart),
		entry(RDFT, forwardOnly|RealToReal, 2, 2, initRDFT[T], (*context[T]).realPart),
		entry(RDFT, forwardOnly|RealToImaginary, 4, 2, initRDFT[T], (*context[T]).imaginaryPart),
		entry(RDFT, forwardOnly|RealToImaginary, 2, 2, initRDFT[T], (*context[T]).imaginaryPart),
		entry(RDFT, inverseOnly, 4, 2, initRDFT[T], (*context[T]).inverseRDFT),
		entry(DCT, forwardOnly, 2, 0, initDCT[T], (*context[T]).dct),
		entry(DCT, inverseOnly, 2, 0, initDCT[T], (*context[T]).inverseDCT),
		entry(DCTI, 0, 2, 2, initSymmetric[T], (*context[T]).dctI),
		entry(DSTI, 0, 2, 2, initSymmetric[T], (*context[T]).dstI),
	}
}

// initRDFT prepares a transform of real numbers. The table of factors contains 8 factors for the scale, and then the
// cosines and the sines. Refer to [codelet.init].
func initRDFT[T Sample](s *context[T], r *request) error {
	flags := r.flags &^ (RealToReal | RealToImaginary)
	if err := s.addSub(FFT, flags, anyDirection, r.n/2, r.inverse, r.scale); err != nil {
		return err
	}
	m, first, side, sign := s.scale, 1.0, 0.5, T(-1)
	if r.inverse {
		m, first, side, sign = 2*s.scale, 0.5, -0.5, 1
	}
	fifth := convert[T](-0.5 * m)
	if r.flags&RealToReal != 0 {
		fifth = T(float32(1) / float32(s.scale))
	}
	s.factors = []T{
		convert[T](first * m), convert[T](first * m), convert[T](m), convert[T](-m),
		convert[T](0.5 * m), fifth, convert[T](side * m), convert[T](-side * m),
	}
	n, frequency := (r.n+3)/4, 2*math.Pi/float64(r.n)
	for i := range n {
		s.factors = append(s.factors, convert[T](libm.Cos(float64(i)*frequency)))
	}
	for i := range n {
		v := convert[T](libm.Cos(float64(float64(r.n-i*4) / 4 * frequency)))
		s.factors = append(s.factors, v*sign)
	}
	s.factors = append(s.factors, 0) // The functions for the real or the imaginary part read one more sine.
	return nil
}

// convertRDFT changes the results of an FFT to those of an RDFT, or the opposite.
//
// Parameters:
//   - data: the numbers. The function changes them.
func (s *context[T]) convertRDFT(data []Complex[T]) {
	n, quarter, f := s.n/2, s.n/4, s.factors
	first := data[0]
	data[0] = Complex[T]{mul(f[0], first.Re+first.Im), mul(f[1], first.Re-first.Im)}
	data[quarter] = Complex[T]{mul(f[2], data[quarter].Re), mul(f[3], data[quarter].Im)}
	s.tables.kernels.separate.Best(data[:n], f[:8+2*quarter])
}

// separate is the plain version of the kernel separate. It converts all results of an FFT that are not at the start or in the middle.
//
// Parameters:
//   - data: the numbers. The function changes them.
//   - factors: the factors of [initRDFT].
func separate[T Sample](data []Complex[T], factors []T) { separateFrom(data, factors, 1) }

// separateFrom does the work of [separate], but not for the first and the last results.
//
// Parameters:
//   - data, factors: refer to separate.
//   - start: the index of the first result.
func separateFrom[T Sample](data []Complex[T], factors []T, start int) {
	n, quarter, f := len(data), len(data)/2, factors[:8]
	cos, sin := factors[8:][:quarter], factors[8+quarter:][:quarter]
	for i := start; i < quarter; i++ {
		a, b := data[i], data[n-i]
		even := Complex[T]{mul(f[4], a.Re+b.Re), mul(f[5], a.Im-b.Im)}
		odd := Complex[T]{mul(f[6], a.Im+b.Im), mul(f[7], a.Re-b.Re)}.times(Complex[T]{cos[i], sin[i]})
		data[i] = Complex[T]{even.Re + odd.Re, odd.Im - even.Im}
		data[n-i] = Complex[T]{even.Re - odd.Re, odd.Im + even.Im}
	}
}

// AddProducts multiplies the results of two forward transforms of the type [RDFT] and adds the products to a third. This is a
// convolution of the two sounds.
//
// Parameters:
//   - sum: the numbers that the function changes. As in all results of the transform, the last number is real.
//   - a, b: the factors. They must have the same length as sum.
func AddProducts[T Sample](sum, a, b []Complex[T]) {
	last := len(sum) - 1
	tablesOf[T]().kernels.addProducts.Best(sum[:last], a[:last], b[:last])
	sum[last].Re += mul(a[last].Re, b[last].Re)
}

// addProducts is the plain version of the kernel addProducts.
//
// Parameters: refer to [AddProducts]. All products are complex.
func addProducts[T Sample](sum, a, b []Complex[T]) {
	a, b = a[:len(sum)], b[:len(sum)]
	if isFixed[T]() {
		for i, x := range a {
			sum[i] = sum[i].plus(x.timesFixed(b[i]))
		}
		return
	}
	for i, x := range a {
		sum[i] = sum[i].plus(x.timesReal(b[i]))
	}
}

// rdft calculates the transform from real to complex numbers. Refer to [Transform.Real].
func (s *context[T]) rdft(dst, src []T, _ int) {
	data, n := ToComplex(dst), s.n/2
	s.subs[0].transform(data, ToComplex(src), 1)
	s.convertRDFT(data)
	data[n] = Complex[T]{data[0].Im, 0}
	data[0].Im = 0
}

// inverseRDFT calculates the transform from complex to real numbers. Refer to [Transform.Real].
func (s *context[T]) inverseRDFT(dst, src []T, _ int) {
	data, n := ToComplex(src), s.n/2
	data[0].Im = data[n].Re
	s.convertRDFT(data)
	s.subs[0].transform(ToComplex(dst), data, 1)
}

// part calculates the real or the imaginary part of two results of an RDFT.
//
// Parameters:
//   - a, b: the results of the FFT for the positions i and n/2-i.
//   - i: the position.
//   - imaginary: true for the imaginary part.
func (s *context[T]) part(a, b Complex[T], i int, imaginary bool) (even, odd T) {
	f := s.factors
	cos, sin := f[8+i], f[8+(s.n+3)/4+i]
	x, y := mul(f[6], a.Im+b.Im), mul(f[7], a.Re-b.Re)
	// These products do not have the correct scale for fixed-point numbers. FFmpeg does the same.
	if imaginary {
		return mul(f[5], a.Im-b.Im), T(x*sin) + T(y*cos)
	}
	return mul(f[4], a.Re+b.Re), T(x*cos) - T(y*sin)
}

// transformHalf calculates the FFT for the functions that give only a part of the RDFT. It returns the real part of
// the last result.
//
// Parameters:
//   - dst, src: the output and the input.
func (s *context[T]) transformHalf(dst, src []T) (last T) {
	data, quarter, f := ToComplex(dst), s.n/4, s.factors
	s.subs[0].transform(data, ToComplex(src), 1)
	first := data[0]
	data[0].Re = mul(f[0], first.Re+first.Im)
	data[quarter].Re = mul(f[2], data[quarter].Re)
	return mul(f[1], first.Re-first.Im)
}

// realPart calculates the real parts of an RDFT. Refer to [Transform.Real].
func (s *context[T]) realPart(dst, src []T, _ int) {
	last := s.transformHalf(dst, src)
	data, n, quarter := ToComplex(dst), s.n/2, s.n/4
	odd := s.n%4 != 0
	var middle T
	if odd {
		x, y := s.part(data[quarter], data[quarter+1], quarter, false)
		middle = x - y
	} else {
		data[quarter].Im = mul(s.factors[3], data[quarter].Im)
	}
	for i := 1; i <= quarter; i++ {
		x, y := s.part(data[i], data[n-i], i, false)
		dst[i], dst[s.n-i] = x+y, x-y
	}
	for i := 1; i < quarter; i++ {
		dst[n-i] = dst[s.n-i]
	}
	dst[n] = last
	if odd {
		dst[quarter+1] = middle * s.factors[5]
	}
}

// imaginaryPart calculates the imaginary parts of an RDFT. Refer to [Transform.Real].
func (s *context[T]) imaginaryPart(dst, src []T, _ int) {
	s.transformHalf(dst, src)
	data, n, quarter := ToComplex(dst), s.n/2, s.n/4
	odd := s.n%4 != 0
	var middle T
	if odd {
		x, y := s.part(data[quarter], data[quarter+1], quarter, true)
		middle = x + y
	} else {
		data[quarter].Im = mul(s.factors[3], data[quarter].Im)
	}
	for i := 1; i <= quarter; i++ {
		x, y := s.part(data[i], data[n-i], i, true)
		dst[i-1], dst[s.n-i-1] = y-x, x+y
	}
	for i := 1; i <= quarter; i++ {
		dst[n-i] = dst[s.n-i]
	}
	if odd {
		dst[quarter] = middle
	}
}

// halfScale prepares the length and the scale of an inverse transform that uses an RDFT.
//
// Parameters:
//   - r: the parameters of the transform.
func (s *context[T]) halfScale(r *request) (n int, scale float64) {
	if r.inverse {
		s.n *= 2
		return 2 * r.n, r.scale * 0.5
	}
	return r.n, r.scale
}

// initDCT prepares a cosine transform. Refer to [codelet.init].
func initDCT[T Sample](s *context[T], r *request) error {
	n, scale := s.halfScale(r)
	if err := s.addSub(RDFT, r.flags, anyDirection, n, r.inverse, scale); err != nil {
		return err
	}
	frequency, factor := math.Pi/float64(2*n), 2.0
	if r.inverse {
		factor = 1
	}
	for i := range n {
		s.factors = append(s.factors, convert[T](libm.Cos(float64(i)*frequency)*factor))
	}
	for i := range n / 2 {
		v := 0.0
		if r.inverse {
			v = 0.5 / libm.Sin(float64(2*i+1)*frequency)
		} else {
			v = libm.Cos(float64(n-2*i-1) * frequency)
		}
		s.factors = append(s.factors, convert[T](v))
	}
	return nil
}

// halve returns x/2. For a fixed-point number, it rounds down.
//
// Parameters:
//   - x: the number.
func halve[T Sample](x T) T {
	if isFixed[T]() {
		return T(int32(x) >> 1)
	}
	return T(x / 2)
}

// dct calculates the transform DCT-II. Refer to [Transform.Real].
func (s *context[T]) dct(dst, src []T, _ int) {
	n, f := s.n, s.factors
	for i := range n / 2 {
		a, b := src[i], src[n-i-1]
		x, y := halve(a+b), mul(a-b, f[n+i])
		src[i], src[n-i-1] = x+y, x-y
	}
	s.subs[0].transformReal(dst, src, 1)
	next := dst[n]
	for i := n - 2; i > 0; i -= 2 {
		v := Complex[T]{f[n-i], f[i]}.times(Complex[T]{dst[i], dst[i+1]})
		dst[i], dst[i+1] = v.Im, next
		next += v.Re
	}
	dst[0], dst[1] = mul(f[0], dst[0]), next
}

// inverseDCT calculates the transform DCT-III. Refer to [Transform.Real].
func (s *context[T]) inverseDCT(dst, src []T, _ int) {
	n, f := s.n, s.factors
	last := src[n-1]
	if isFixed[T]() {
		src[n] = round[T](2 * int64(last)) // FFmpeg loses almost all bits of this number.
	} else {
		src[n] = 2 * last
	}
	for i := n - 2; i >= 2; i -= 2 {
		v := Complex[T]{f[n-i], f[i]}.times(Complex[T]{src[i], src[i-1] - src[i+1]})
		src[i+1], src[i] = v.Re, v.Im
	}
	s.subs[0].transformReal(dst, src, 1)
	for i := range n / 2 {
		a, b := dst[i], dst[n-i-1]
		x, y := a+b, mul(a-b, f[n+i])
		dst[i], dst[n-i-1] = x+y, x-y
	}
}

// initSymmetric prepares the transform DCT-I or DST-I, which is an RDFT of a signal with symmetry. Refer to
// [codelet.init].
func initSymmetric[T Sample](s *context[T], r *request) error {
	n, scale := s.halfScale(r)
	length, flag := 2*(n-1), RealToReal
	if s.codelet.kind == DSTI {
		length, flag = 2*(n+1), RealToImaginary
	}
	s.factors = make([]T, 2*(n+1))
	return s.addSub(RDFT, r.flags|flag, anyDirection, length, false, scale)
}

// dctI calculates the transform DCT-I. Refer to [Transform.Real].
func (s *context[T]) dctI(dst, src []T, stride int) {
	n, tmp := s.n-1, s.factors
	for i := range n {
		tmp[i] = src[i*stride]
		tmp[2*n-i] = tmp[i]
	}
	tmp[n] = src[n*stride]
	s.subs[0].transformReal(dst, tmp, 1)
}

// dstI calculates the transform DST-I. Refer to [Transform.Real].
func (s *context[T]) dstI(dst, src []T, stride int) {
	n, tmp := s.n+1, s.factors
	for i := 1; i < n; i++ {
		v := src[(i-1)*stride]
		tmp[i], tmp[2*n-i] = -v, v
	}
	tmp[0], tmp[n] = 0, 0
	s.subs[0].transformReal(dst, tmp, 1)
}
