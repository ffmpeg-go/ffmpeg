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

// mdctCodelets returns the codelets for the MDCT.
func mdctCodelets[T Sample]() []*codelet[T] {
	entry := func(flags Flags, factor, priority int, init func(*context[T], *request) error,
		transform func(*context[T], []T, []T, int)) *codelet[T] {
		return &codelet[T]{
			kind: MDCT, flags: outOfPlace | flags, factors: []int{factor, anyFactor}, needed: 2,
			minN: 2, maxN: unlimited, priority: priority, init: init, real: transform,
		}
	}
	all := []*codelet[T]{
		entry(forwardOnly, 2, basePriority, initMDCT[T], (*context[T]).mdct),
		entry(inverseOnly, 2, basePriority, initMDCT[T], (*context[T]).inverseMDCT),
		entry(forwardOnly, 2, minPriority, nil, (*context[T]).slowMDCT),
		entry(inverseOnly, 2, minPriority, nil, (*context[T]).slowInverseMDCT),
		entry(InPlace|FullInverse, 2, basePriority, initFullInverse[T], (*context[T]).fullInverseMDCT),
	}
	for _, factor := range []int{3, 5, 7, 9, 15} {
		forward := entry(forwardOnly, factor, basePriority, initCompoundMDCT[T], (*context[T]).compoundMDCT)
		inverse := entry(inverseOnly, factor, basePriority, initCompoundMDCT[T], (*context[T]).compoundInverseMDCT)
		forward.minN, inverse.minN = 2*factor, 2*factor
		all = append(all, forward, inverse)
	}
	return all
}

// setFactors calculates the factors that the MDCT uses before and after the FFT. For an inverse transform, the first
// half of the table has the order of the input.
func (s *context[T]) setFactors() {
	n := s.n / 2
	theta := 1.0 / 8
	if s.scale < 0 {
		theta += float64(n)
	}
	scale := math.Sqrt(math.Abs(s.scale))
	table := make([]Complex[T], n)
	for i := range table {
		alpha := float64(math.Pi/2*(float64(i)+theta)) / float64(n)
		table[i] = Complex[T]{convert[T](libm.Cos(alpha) * scale), convert[T](libm.Sin(alpha) * scale)}
	}
	if s.exp = table; s.inverse {
		s.exp = make([]Complex[T], n, 2*n)
		for i, from := range s.lookup[:n] {
			s.exp[i] = table[from]
		}
		s.exp = append(s.exp, table...)
	}
}

// initMDCT prepares an MDCT. Refer to [codelet.init].
func initMDCT[T Sample](s *context[T], r *request) error {
	want := scatter
	if r.inverse {
		want = gather
	}
	flags := r.flags&^outOfPlace | InPlace
	if err := s.addSub(FFT, flags|preshuffle, want, r.n/2, r.inverse, r.scale); err != nil {
		if err := s.addSub(FFT, flags, want, r.n/2, r.inverse, r.scale); err != nil {
			return err
		}
	}
	if s.lookup = identity(r.n / 2); s.subs[0].flags&preshuffle != 0 {
		copy(s.lookup, s.subs[0].lookup)
	}
	s.setFactors()
	if !r.inverse {
		s.tmp = make([]Complex[T], r.n/2)
	} else {
		for i := range s.lookup {
			s.lookup[i] *= 2 // The index of a real number.
		}
	}
	return nil
}

// fold returns the sum of two samples. For fixed-point numbers, it divides the sum by 64.
//
// Parameters:
//   - a, b: the samples.
func fold[T Sample](a, b T) T {
	if isFixed[T]() {
		return T((int32(a) + int32(b) + 32) >> 6)
	}
	return a + b
}

// foldInput makes one complex number for the FFT from four samples.
//
// Parameters:
//   - src: the samples.
//   - k: the position. It is an even number.
//   - n: the number of coefficients.
func foldInput[T Sample](src []T, k, n int) Complex[T] {
	if k < n {
		return Complex[T]{fold(-src[n+k], src[n-1-k]), fold(-src[3*n+k], -src[3*n-1-k])}
	}
	return Complex[T]{fold(-src[n+k], -src[5*n-1-k]), fold(src[k-n], -src[3*n-1-k])}
}

// mdct calculates the MDCT. Refer to [Transform.Real].
func (s *context[T]) mdct(dst, src []T, stride int) {
	n := s.n / 2
	z := ToComplex(dst)
	for i := range s.tmp {
		s.tmp[i] = foldInput(src, 2*i, n)
	}
	s.tables.kernels.rotate.Best(s.tmp, s.exp)
	for i, to := range s.lookup {
		z[to] = s.tmp[i].swapped()
	}
	s.subs[0].transform(z, z, 1)
	if stride == 1 {
		s.tables.kernels.unfold.Best(z[:n], s.exp, false)
		return
	}
	for i := range n / 2 {
		a, b := n/2+i, n/2-i-1
		s.unfoldTo(dst, z[a], z[b], a, b, stride)
	}
}

// unfoldTo makes four coefficients from two results of the FFT.
//
// Parameters:
//   - dst: the coefficients.
//   - va, vb: the results.
//   - a, b: the positions of the results.
//   - stride: the distance between two coefficients.
func (s *context[T]) unfoldTo(dst []T, va, vb Complex[T], a, b, stride int) {
	x, y := va.times(s.exp[a].swapped()), vb.times(s.exp[b].swapped())
	dst[(2*b+1)*stride], dst[2*a*stride] = x.Re, x.Im
	dst[(2*a+1)*stride], dst[2*b*stride] = y.Re, y.Im
}

// inverseMDCT calculates the inverse MDCT. Refer to [Transform.Real].
func (s *context[T]) inverseMDCT(dst, src []T, stride int) {
	n := s.n / 2
	z := ToComplex(dst)[:n]
	last := (2*n - 1) * stride
	for i, k := range s.lookup {
		at := int(k) * stride
		z[i] = Complex[T]{src[last-at], src[at]}
	}
	s.tables.kernels.rotate.Best(z, s.exp[:n])
	s.subs[0].transform(z, z, 1)
	s.tables.kernels.unfold.Best(z, s.exp[n:], true)
}

// rotate is the plain version of the kernel rotate. It multiplies the numbers by factors.
//
// Parameters:
//   - z: the numbers.
//   - w: the factors.
func rotate[T Sample](z, w []Complex[T]) {
	w = w[:len(z)]
	for i, v := range z {
		if isFixed[T]() {
			z[i] = v.timesFixed(w[i])
		} else {
			z[i] = v.timesReal(w[i])
		}
	}
}

// unfold is the plain version of the kernel unfold. It is the last part of an MDCT with the stride 1.
//
// Parameters:
//   - z: the results of the FFT. The function changes them to coefficients, or to samples for an inverse transform.
//   - w: the factors.
//   - inverse: true for an inverse transform.
func unfold[T Sample](z, w []Complex[T], inverse bool) { unfoldFrom(z, w, inverse, 0) }

// unfoldFrom does the work of [unfold], but not for the results in the middle.
//
// Parameters:
//   - z, w, inverse: refer to unfold.
//   - start: the number of results to ignore on each side of the middle.
func unfoldFrom[T Sample](z, w []Complex[T], inverse bool, start int) {
	half := len(z) / 2 // An odd number of results leaves the last result as it is.
	w = w[:len(z)]
	for i := start; i < half; i++ {
		a, b := half+i, half-1-i
		x, y := z[a], z[b]
		if inverse {
			x, y = x.swapped().times(w[a].swapped()), y.swapped().times(w[b].swapped())
		} else {
			x, y = x.times(w[a].swapped()).swapped(), y.times(w[b].swapped()).swapped()
		}
		z[a], z[b] = Complex[T]{x.Re, y.Im}, Complex[T]{y.Re, x.Im}
	}
}

// slowMDCT calculates the MDCT from its definition. Refer to [Transform.Real].
func (s *context[T]) slowMDCT(dst, src []T, stride int) {
	n := s.n
	phase := math.Pi / (4 * float64(n))
	for i := range n {
		sum := 0.0
		for j, v := range src[:2*n] {
			a := (2*j + 1 + n) * (2*i + 1)
			sum += float64(toDouble(v) * libm.Cos(float64(a)*phase))
		}
		dst[i*stride] = convert[T](sum * s.scale)
	}
}

// slowInverseMDCT calculates the inverse MDCT from its definition. Refer to [Transform.Real].
func (s *context[T]) slowInverseMDCT(dst, src []T, stride int) {
	n := s.n
	phase := math.Pi / (4 * float64(n))
	for i := range n / 2 {
		first, second := 0.0, 0.0
		down := phase * float64(2*n-2*i-1)
		up := phase * float64(3*n+2*i+1)
		for j := range n {
			a, v := float64(2*j+1), toDouble(src[j*stride])
			first += float64(libm.Cos(a*down) * v)
			second += float64(libm.Cos(a*up) * v)
		}
		dst[i] = convert[T](first * s.scale)
		dst[i+n/2] = convert[T](-second * s.scale)
	}
}

// initFullInverse prepares an inverse MDCT that makes all samples. Refer to [codelet.init].
func initFullInverse[T Sample](s *context[T], r *request) error {
	return s.addSub(MDCT, r.flags&^FullInverse, anyDirection, r.n, true, r.scale)
}

// fullInverseMDCT calculates the inverse MDCT and copies the symmetrical parts. Refer to [Transform.Real].
func (s *context[T]) fullInverseMDCT(dst, src []T, stride int) {
	n := s.n
	s.subs[0].transformReal(dst[n/2:], src, stride)
	for i := range n / 2 {
		dst[i*stride] = -dst[(n-i-1)*stride]
		dst[(2*n-i-1)*stride] = dst[(n+i)*stride]
	}
}

// initCompoundMDCT prepares an MDCT with an odd factor and a power of two. Refer to [codelet.init].
func initCompoundMDCT[T Sample](s *context[T], r *request) error {
	n, factor := r.n/2, s.codelet.factors[0]
	flags := r.flags&^outOfPlace | InPlace | preshuffle
	if err := s.addSub(FFT, flags, scatter, n/factor, r.inverse, r.scale); err != nil {
		return err
	}
	if err := s.setCompoundLookup(r.direction, r.inverse, factor, n/factor); err != nil {
		return err
	}
	if factor == 15 { // This transform also has two factors, and thus its input has a different order.
		var ordered [15]int32
		for k := 0; k < n; k += 15 {
			copy(ordered[:], s.lookup[k:])
			for j := range 5 {
				for i := range 3 {
					s.lookup[k+j*3+i] = ordered[(j*3+i*5)%15]
				}
			}
		}
	}
	s.setFactors()
	for i := range n {
		s.lookup[i] *= 2 // The index of a real number.
	}
	s.tmp = make([]Complex[T], n)
	s.small = smallTransform[T](factor)
	return nil
}

// compoundInverseMDCT calculates an inverse MDCT with an odd factor. Refer to [Transform.Real].
func (s *context[T]) compoundInverseMDCT(dst, src []T, stride int) {
	n, m, factor := s.n/2, s.subs[0].n, s.codelet.factors[0]
	z, input := ToComplex(dst)[:n], s.input[:factor]
	last := (2*n - 1) * stride
	for i := range m {
		exp := s.exp[i*factor:]
		for j, k := range s.lookup[i*factor:][:factor] {
			at := int(k) * stride
			input[j] = Complex[T]{src[last-at], src[at]}.times(exp[j])
		}
		s.small(s.tmp[s.subs[0].lookup[i]:], input, m, s.tables)
	}
	s.transformParts()
	for i, from := range s.lookup[n:][:n/2*2] {
		z[i] = s.tmp[from]
	}
	s.tables.kernels.unfold.Best(z, s.exp[n:], true)
}

// transformParts calculates the second FFT of a transform with an odd factor.
func (s *context[T]) transformParts() {
	m := s.subs[0].n
	for i := 0; i < len(s.tmp); i += m {
		part := s.tmp[i:][:m]
		s.subs[0].transform(part, part, 1)
	}
}

// compoundMDCT calculates an MDCT with an odd factor. Refer to [Transform.Real].
func (s *context[T]) compoundMDCT(dst, src []T, stride int) {
	n, m, factor := s.n/2, s.subs[0].n, s.codelet.factors[0]
	input := s.input[:factor]
	for i := range m {
		for j, k := range s.lookup[i*factor:][:factor] {
			v := foldInput(src, int(k), n).times(s.exp[k>>1])
			input[j] = Complex[T]{v.Im, v.Re}
		}
		s.small(s.tmp[s.subs[0].lookup[i]:], input, m, s.tables)
	}
	s.transformParts()
	order := s.lookup[n:]
	if stride == 1 {
		z := ToComplex(dst)[:n]
		for i, from := range order[:n/2*2] {
			z[i] = s.tmp[from]
		}
		s.tables.kernels.unfold.Best(z, s.exp, false)
		return
	}
	for i := range n / 2 {
		a, b := n/2+i, n/2-i-1
		s.unfoldTo(dst, s.tmp[order[a]], s.tmp[order[b]], a, b, stride)
	}
}
