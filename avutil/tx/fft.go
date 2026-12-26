// Copyright (c) Lynne
//
// Power of two FFT:
// Copyright (c) Lynne
// Copyright (c) 2008 Loren Merritt
// Copyright (c) 2002 Fabrice Bellard
// Partly based on libdjbfft by D. J. Bernstein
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
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

// fft3 is a transform with the length 3.
//
// Parameters:
//   - dst: the output.
//   - src: the input.
//   - stride: the distance between two numbers of the output.
//   - tab: the factors.
func fft3[T Sample](dst, src []Complex[T], stride int, tab *tables[T]) {
	c, a, b := tab.three, src[1], src[2]
	first := src[0]
	x, y := Complex[T]{a.Im - b.Im, a.Re - b.Re}, a.plus(b)
	dst[0] = first.plus(y)
	if isFixed[T]() {
		dst[stride] = first.minus(Complex[T]{mul2(c[1], y.Re, c[0], x.Re), mul2(c[1], y.Im, -c[0], x.Im)})
		dst[2*stride] = first.minus(Complex[T]{mul2(c[1], y.Re, -c[0], x.Re), mul2(c[1], y.Im, c[0], x.Im)})
		return
	}
	x, y = x.scaled(c[0]), y.scaled(c[1])
	dst[stride] = Complex[T]{first.Re - y.Re + x.Re, first.Im - y.Im - x.Im}
	dst[2*stride] = Complex[T]{first.Re - y.Re - x.Re, first.Im - y.Im + x.Im}
}

// fft5 is a transform with the length 5. Refer to [fft3].
func fft5[T Sample](dst, src []Complex[T], stride int, tab *tables[T]) {
	fft5At(dst, src, tab, [5]int{0, stride, 2 * stride, 3 * stride, 4 * stride})
}

// fft5At is a transform with the length 5.
//
// Parameters:
//   - dst: the output.
//   - src: the input.
//   - tab: the factors.
//   - at: the position of each number in the output.
func fft5At[T Sample](dst, src []Complex[T], tab *tables[T], at [5]int) {
	c, first := &tab.five, src[0]
	t0, d1 := src[1].plus(src[4]), src[1].minus(src[4])
	t2, d3 := src[2].plus(src[3]), src[2].minus(src[3])
	dst[at[0]] = Complex[T]{first.Re + t0.Re + t2.Re, first.Im + t0.Im + t2.Im}

	t4 := Complex[T]{mul2(c[0], t2.Re, -c[1], t0.Re), mul2(c[0], t2.Im, -c[1], t0.Im)}
	t0 = Complex[T]{mul2(c[0], t0.Re, -c[1], t2.Re), mul2(c[0], t0.Im, -c[1], t2.Im)}
	// These sums have the real and the imaginary parts in the opposite order.
	t5 := Complex[T]{mul2(c[2], d3.Im, -c[3], d1.Im), mul2(c[2], d3.Re, -c[3], d1.Re)}
	t1 := Complex[T]{mul2(c[2], d1.Im, c[3], d3.Im), mul2(c[2], d1.Re, c[3], d3.Re)}

	z0, z3 := t0.minus(t1), t0.plus(t1)
	z2, z1 := t4.minus(t5), t4.plus(t5)
	dst[at[1]] = Complex[T]{first.Re + z3.Re, first.Im + z0.Im}
	dst[at[2]] = Complex[T]{first.Re + z2.Re, first.Im + z1.Im}
	dst[at[3]] = Complex[T]{first.Re + z1.Re, first.Im + z2.Im}
	dst[at[4]] = Complex[T]{first.Re + z0.Re, first.Im + z3.Im}
}

// fft7 is a transform with the length 7. Refer to [fft3].
func fft7[T Sample](dst, src []Complex[T], stride int, tab *tables[T]) {
	c, first := &tab.seven, src[0]
	t0, t1 := src[1].plus(src[6]), src[1].minus(src[6])
	t2, t3 := src[2].plus(src[5]), src[2].minus(src[5])
	t4, t5 := src[3].plus(src[4]), src[3].minus(src[4])
	dst[0] = first.plus(t0).plus(t2).plus(t4)

	z0 := Complex[T]{
		mul3(c[0].Re, t0.Re, -c[2].Re, t4.Re, -c[1].Re, t2.Re),
		mul3(c[0].Re, t0.Im, -c[1].Re, t2.Im, -c[2].Re, t4.Im),
	}
	z1 := Complex[T]{
		mul3(c[0].Re, t4.Re, -c[1].Re, t0.Re, -c[2].Re, t2.Re),
		mul3(c[0].Re, t4.Im, -c[1].Re, t0.Im, -c[2].Re, t2.Im),
	}
	z2 := Complex[T]{
		mul3(c[0].Re, t2.Re, -c[2].Re, t0.Re, -c[1].Re, t4.Re),
		mul3(c[0].Re, t2.Im, -c[2].Re, t0.Im, -c[1].Re, t4.Im),
	}
	s0 := Complex[T]{
		mul3(c[2].Im, t1.Im, c[1].Im, t5.Im, -c[0].Im, t3.Im),
		mul3(c[0].Im, t1.Re, c[1].Im, t3.Re, c[2].Im, t5.Re),
	}
	s2 := Complex[T]{
		mul3(c[0].Im, t5.Im, c[2].Im, t3.Im, -c[1].Im, t1.Im),
		mul3(c[2].Im, t3.Re, c[0].Im, t5.Re, -c[1].Im, t1.Re),
	}
	s4 := Complex[T]{
		mul3(c[2].Im, t5.Im, c[1].Im, t3.Im, c[0].Im, t1.Im),
		mul3(c[2].Im, t1.Re, c[1].Im, t5.Re, -c[0].Im, t3.Re),
	}
	// The real and the imaginary parts use the sums in a different order.
	s0.Re, s4.Re = s4.Re, s0.Re
	a0, b0 := z0.plus(s0), z0.minus(s0)
	a1, b1 := z1.plus(s2), z1.minus(s2)
	a2, b2 := z2.plus(s4), z2.minus(s4)
	dst[1*stride] = Complex[T]{first.Re + a0.Re, first.Im + b0.Im}
	dst[2*stride] = Complex[T]{first.Re + b1.Re, first.Im + a1.Im}
	dst[3*stride] = Complex[T]{first.Re + a2.Re, first.Im + b2.Im}
	dst[4*stride] = Complex[T]{first.Re + b2.Re, first.Im + a2.Im}
	dst[5*stride] = Complex[T]{first.Re + a1.Re, first.Im + b1.Im}
	dst[6*stride] = Complex[T]{first.Re + b0.Re, first.Im + a0.Im}
}

// fft9 is a transform with the length 9. Refer to [fft3].
func fft9[T Sample](dst, src []Complex[T], stride int, tab *tables[T]) {
	c, first := &tab.nine, src[0]
	t0, t1 := src[1].plus(src[8]), src[1].minus(src[8])
	t2, t3 := src[2].plus(src[7]), src[2].minus(src[7])
	t4, t5 := src[3].plus(src[6]), src[3].minus(src[6])
	t6, t7 := src[4].plus(src[5]), src[4].minus(src[5])
	w0, w1, w2, w3 := t0.minus(t6), t2.minus(t6), t1.minus(t7), t3.plus(t7)
	z0, z1 := first.plus(t4), t0.plus(t2).plus(t6)
	dst[0] = z0.plus(z1)

	y3 := t1.minus(t3).plus(t7).scaled(c[0].Im)
	x3 := z0.plus(z1.scaled(c[0].Re))
	z0 = first.plus(t4.scaled(c[0].Re))
	x1 := Complex[T]{mul2(c[1].Re, w0.Re, c[2].Im, w1.Re), mul2(c[1].Re, w0.Im, c[2].Im, w1.Im)}
	x2 := Complex[T]{mul2(c[2].Im, w0.Re, -c[3].Re, w1.Re), mul2(c[2].Im, w0.Im, -c[3].Re, w1.Im)}
	y1 := Complex[T]{mul2(c[1].Im, w2.Re, c[2].Re, w3.Re), mul2(c[1].Im, w2.Im, c[2].Re, w3.Im)}
	y2 := Complex[T]{mul2(c[2].Re, w2.Re, -c[3].Im, w3.Re), mul2(c[2].Re, w2.Im, -c[3].Im, w3.Im)}
	y0 := t5.scaled(c[0].Im)

	x4, y4 := z0.minus(x1.plus(x2)), y0.minus(y1.minus(y2))
	x1, y1 = z0.plus(x1), y0.plus(y1)
	x2, y2 = z0.plus(x2), y2.minus(y0)
	for i, v := range [4][2]Complex[T]{{x1, y1}, {x2, y2}, {x3, y3}, {x4, y4}} {
		x, y := v[0], v[1]
		dst[(1+i)*stride] = Complex[T]{x.Re + y.Im, x.Im - y.Re}
		dst[(8-i)*stride] = Complex[T]{x.Re - y.Im, x.Im + y.Re}
	}
}

// fft15 is a transform with the length 15. Refer to [fft3].
func fft15[T Sample](dst, src []Complex[T], stride int, tab *tables[T]) {
	var tmp [15]Complex[T]
	for i := range 5 {
		fft3(tmp[i:], src[3*i:][:3], 5, tab)
	}
	for i, at := range [3][5]int{{0, 6, 12, 3, 9}, {10, 1, 7, 13, 4}, {5, 11, 2, 8, 14}} {
		for j := range at {
			at[j] *= stride
		}
		fft5At(dst, tmp[5*i:][:5], tab, at)
	}
}

// smallTransform returns the transform with an odd length, or nil.
//
// Parameters:
//   - n: the length.
func smallTransform[T Sample](n int) func(dst, src []Complex[T], stride int, tab *tables[T]) {
	switch n {
	case 3:
		return fft3[T]
	case 5:
		return fft5[T]
	case 7:
		return fft7[T]
	case 9:
		return fft9[T]
	case 15:
		return fft15[T]
	}
	return nil
}

// combine joins the three parts of a split-radix transform. The first part contains a half of the numbers, and the
// others contain a quarter.
//
// Parameters:
//   - z: the numbers.
//   - cos: the table of [tables.cos] for the length.
func combine[T Sample](z []Complex[T], cos []T) {
	n := len(z) / 4
	z0, z1, z2, z3 := z[:n], z[n:][:n], z[2*n:][:n], z[3*n:][:n]
	cos = cos[:n+1]
	for i := range z0 {
		u, v := z2[i], z3[i]
		// The short transforms do not multiply by 1. This changes the last bit of a fixed-point number.
		if w := (Complex[T]{cos[i], cos[n-i]}); i == 0 && n <= 4 {
		} else if isFixed[T]() {
			u, v = u.timesFixed(w.conjugate()), v.timesFixed(w)
		} else {
			u, v = u.timesReal(w.conjugate()), v.timesReal(w)
		}
		a, b, sum, difference := z0[i], z1[i], u.plus(v), u.minus(v)
		z0[i], z2[i] = a.plus(sum), a.minus(sum)
		z1[i] = Complex[T]{b.Re + difference.Im, b.Im - difference.Re}
		z3[i] = Complex[T]{b.Re - difference.Im, b.Im + difference.Re}
	}
}

// splitRadixFFT is a transform with a length that is a power of two. The input has the order of a lookup table from
// [context.setSplitRadixLookup].
//
// Parameters:
//   - dst: the output. It can be the same memory as the input.
//   - src: the input. It has the same length as the output.
//   - tab: the tables.
func splitRadixFFT[T Sample](dst, src []Complex[T], tab *tables[T]) {
	n := len(dst)
	switch n {
	case 1:
		dst[0] = src[0]
	case 2:
		dst[0], dst[1] = src[0].plus(src[1]), src[0].minus(src[1])
	case 4:
		src, dst := (*[4]Complex[T])(src), (*[4]Complex[T])(dst)
		a, b := src[0].plus(src[1]), src[0].minus(src[1])
		sum, difference := src[2].plus(src[3]), src[2].minus(src[3])
		dst[0], dst[2] = a.plus(sum), a.minus(sum)
		dst[1] = Complex[T]{b.Re + difference.Im, b.Im - difference.Re}
		dst[3] = Complex[T]{b.Re - difference.Im, b.Im + difference.Re}
	default:
		splitRadixFFT(dst[:n/2], src[:n/2], tab)
		splitRadixFFT(dst[n/2:][:n/4], src[n/2:][:n/4], tab)
		splitRadixFFT(dst[n/4*3:n], src[n/4*3:n], tab)
		combine(dst, tab.cos(bits.Len(uint(n))-1))
	}
}

// largestExponent is the exponent of the largest power of two with a fast transform. In FFmpeg, it is 17, and the time for
// larger powers of two increases with the square of the size. The filter showcwt needs 18, and showcqt needs 19.
const largestExponent = 20

// fftCodelets returns the codelets for complex numbers.
func fftCodelets[T Sample]() []*codelet[T] {
	const both = outOfPlace | InPlace
	var all []*codelet[T]
	for n := 2; n <= 262144; n *= 2 {
		all = append(all, &codelet[T]{
			kind: FFT, flags: both | preshuffle, factors: []int{2}, needed: 1, minN: n, maxN: n,
			init: func(s *context[T], r *request) error {
				s.setSplitRadixLookup(r.direction)
				return nil
			},
			complex: func(s *context[T], dst, src []Complex[T], _ int) {
				s.tables.kernels.fft.Best(dst[:s.n], src[:s.n], s.tables)
			},
		})
	}
	small := func(n int, flags Flags) *codelet[T] {
		transform := smallTransform[T](n)
		return &codelet[T]{
			kind: FFT, flags: both | flags, factors: []int{n}, needed: 1, minN: n, maxN: n, init: initSmall[T],
			complex: func(s *context[T], dst, src []Complex[T], stride int) { transform(dst, src, stride, s.tables) },
		}
	}
	for _, n := range []int{3, 5, 7, 9, 15} {
		all = append(all, small(n, preshuffle))
	}
	for _, n := range []int{3, 5, 7, 9} {
		all = append(all, small(n, forwardOnly))
	}
	anyLength := func(flags Flags, maxN, priority int, init func(*context[T], *request) error,
		transform func(*context[T], []Complex[T], []Complex[T], int)) *codelet[T] {
		return &codelet[T]{
			kind: FFT, flags: flags, factors: []int{anyFactor}, needed: 1, minN: 2, maxN: maxN, priority: priority,
			init: init, complex: transform,
		}
	}
	compound := func(flags Flags) *codelet[T] {
		return &codelet[T]{
			kind: FFT, flags: both | flags, factors: []int{7, 5, 3, 2, anyFactor}, needed: 2, minN: 6, maxN: unlimited,
			init: initCompound[T], complex: (*context[T]).compoundFFT,
		}
	}
	return append(all,
		anyLength(outOfPlace, unlimited, basePriority, initFFT[T], (*context[T]).fft),
		anyLength(both, unlimited, basePriority-512, initFFT[T], (*context[T]).fftInPlace),
		anyLength(both, 65536, basePriority-256, initFFTWithMemory[T], (*context[T]).fft),
		compound(0), compound(preshuffle),
		anyLength(outOfPlace, unlimited, minPriority, nil, (*context[T]).slowFFT),
		anyLength(outOfPlace, 1024, minPriority/2, initSlow[T], (*context[T]).slowFFT),
	)
}

// initSmall prepares a transform with an odd length. Refer to [codelet.init].
func initSmall[T Sample](s *context[T], r *request) error {
	if r.n == 15 {
		s.setInputLookup(r.direction, 3, 5)
	} else if r.flags&preshuffle != 0 {
		s.setDefaultLookup()
	}
	return nil
}

// initFFT prepares a transform that changes the order of the input. Refer to [codelet.init].
func initFFT[T Sample](s *context[T], r *request) error {
	want, inPlace := gather, r.flags&InPlace != 0
	if inPlace {
		want = scatter
	}
	err := s.addSub(FFT, r.flags&^outOfPlace|InPlace|preshuffle, want, r.n, r.inverse, r.scale)
	if err == nil && inPlace {
		s.setCycles()
	}
	return err
}

// initFFTWithMemory prepares a transform that uses more memory to change the order. Refer to [codelet.init].
func initFFTWithMemory[T Sample](s *context[T], r *request) error {
	s.tmp = make([]Complex[T], r.n)
	changed := *r
	changed.flags &^= InPlace
	return initFFT(s, &changed)
}

// fft changes the order of the input and calculates the transform. Refer to [Transform.Complex].
func (s *context[T]) fft(dst, src []Complex[T], stride int) {
	ordered := dst[:s.n]
	if s.flags&InPlace != 0 {
		ordered = s.tmp
	}
	for i, from := range s.subs[0].lookup[:s.n] {
		ordered[i] = src[from]
	}
	s.subs[0].transform(dst, ordered, stride)
}

// fftInPlace changes the order in the memory of the input and calculates the transform. Refer to [Transform.Complex].
func (s *context[T]) fftInPlace(dst, src []Complex[T], stride int) {
	table := s.subs[0].lookup
	for _, first := range s.lookup {
		v := src[first]
		for to := table[first]; ; to = table[to] {
			v, src[to] = src[to], v
			if to == first {
				break
			}
		}
	}
	s.subs[0].transform(dst, src, stride)
}

// initSlow calculates all factors of a slow transform. Refer to [codelet.init].
func initSlow[T Sample](s *context[T], r *request) error {
	s.exp = make([]Complex[T], (r.n-1)*(r.n-1)+1)
	for i := range r.n {
		for j := range r.n {
			s.exp[i*j] = s.slowFactor(i, j)
		}
	}
	return nil
}

// slowFactor returns a factor of the transform.
//
// Parameters:
//   - i: the index in the output.
//   - j: the index in the input.
func (s *context[T]) slowFactor(i, j int) Complex[T] {
	phase := 2 * math.Pi / float64(s.n)
	if !s.inverse {
		phase = -phase
	}
	angle := float64(phase*float64(i)) * float64(j)
	if !isDouble[T]() {
		// The functions of the package math are faster than those of libm, but the last bits can be different. Use the
		// results if these bits have no effect on a number with less precision.
		const limit = 1e-13
		sin, cos := math.Sincos(angle)
		v := Complex[T]{convert[T](cos + limit), convert[T](sin + limit)}
		if v == (Complex[T]{convert[T](cos - limit), convert[T](sin - limit)}) {
			return v
		}
	}
	return Complex[T]{convert[T](libm.Cos(angle)), convert[T](libm.Sin(angle))}
}

// slowFFT calculates a transform from its definition. The planner uses it only for lengths that have no other codelet.
// Refer to [Transform.Complex].
func (s *context[T]) slowFFT(dst, src []Complex[T], stride int) {
	if s.exp != nil && !isFixed[T]() {
		s.slowRealFFT(dst, src, stride)
		return
	}
	for i := range s.n {
		var sum Complex[T]
		for j, v := range src[:s.n] {
			if s.exp != nil {
				sum = sum.plus(v.times(s.exp[i*j]))
			} else {
				sum = sum.plus(v.times(s.slowFactor(i, j)))
			}
		}
		dst[i*stride] = sum
	}
}

// slowRealFFT does the same as slowFFT for floating-point numbers. Its loop has no function calls, thus it is much faster.
func (s *context[T]) slowRealFFT(dst, src []Complex[T], stride int) {
	src = src[:s.n]
	for i := range src {
		var re, im T
		at := 0
		for _, v := range src {
			f := s.exp[at]
			re += T(v.Re*f.Re) - T(v.Im*f.Im)
			im += T(v.Re*f.Im) + T(v.Im*f.Re)
			at += i
		}
		dst[i*stride] = Complex[T]{re, im}
	}
}

// initCompound prepares a transform with a length that is the product of two numbers without a common divisor.
// Refer to [codelet.init].
func initCompound[T Sample](s *context[T], r *request) error {
	flags := r.flags
	err := error(avutil.ErrUnsupported)
	for _, n := range decompose[T](FFT, r.n, r.inverse) {
		m := r.n / n
		if m&(m-1) != 0 { // The transforms for powers of two do not support a stride.
			n, m = m, n
		}
		s.subs = nil
		flags = flags&^InPlace | outOfPlace | preshuffle
		if err = s.addSub(FFT, flags, gather, n, r.inverse, r.scale); err != nil {
			flags &^= preshuffle
			if err = s.addSub(FFT, flags, gather, n, r.inverse, r.scale); err != nil {
				continue
			}
		}
		// Try these options in the order of the speed.
		for _, choice := range []Flags{InPlace | preshuffle, outOfPlace | preshuffle, InPlace, outOfPlace} {
			flags = flags&^(InPlace|outOfPlace|preshuffle) | choice
			if err = s.addSub(FFT, flags, scatter, m, r.inverse, r.scale); err == nil {
				break
			}
		}
		if err == nil {
			break
		}
	}
	if err != nil {
		return err
	}
	first, second := s.subs[0], s.subs[1]
	if err := s.setCompoundLookup(r.direction, false, first.n, second.n); err != nil {
		return err
	}
	s.tmp = make([]Complex[T], r.n)
	ordered := make([]int32, first.n)
	for k := 0; k < r.n; k += first.n {
		copy(ordered, s.lookup[k:])
		for i, from := range first.lookup[:first.n] {
			s.lookup[k+i] = ordered[from]
		}
	}
	if second.flags&InPlace == 0 {
		s.exp = make([]Complex[T], r.n)
	} else if r.flags&preshuffle == 0 {
		s.exp = make([]Complex[T], first.n)
	}
	return nil
}

// compoundFFT calculates a transform with a length that is the product of two numbers. Refer to [Transform.Complex].
func (s *context[T]) compoundFFT(dst, src []Complex[T], stride int) {
	first, second := s.subs[0], s.subs[1]
	n, m := first.n, second.n
	result := s.tmp
	if second.flags&InPlace == 0 {
		result = s.exp
	}
	for i := range m {
		input := src[i*n:]
		if s.codelet.flags&preshuffle == 0 {
			input = s.exp[:n]
			for j, from := range s.lookup[i*n:][:n] {
				input[j] = src[from]
			}
		}
		first.transform(s.tmp[second.lookup[i]:], input, m)
	}
	for i := range n {
		second.transform(result[m*i:][:m], s.tmp[m*i:][:m], 1)
	}
	for i, from := range s.lookup[s.n:] {
		dst[i*stride] = result[from]
	}
}
