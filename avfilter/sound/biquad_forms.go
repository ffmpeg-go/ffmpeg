// Structures of a second-order recursive filter
// Copyright (c) 2006-2008 Rob Sykes
// Copyright (c) 2013 Paul B Mahol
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

// Ported to Go from libavfilter/af_biquads.c in FFmpeg 9.1.

package sound

import (
	"slices"

	"github.com/avsuite-go/ffmpeg/avutil"
)

// biquadState keeps the last values of a filter between two frames. Each structure uses them differently.
type biquadState [4]float64

// biquadForm calculates the output samples with one structure of the filter. All structures give the same result except
// for rounding errors.
//
// Parameters:
//   - a, b: the coefficients. Their meaning depends on the structure.
//   - s: the last values.
//   - in, out: the samples. A function can change the input, because FFmpeg mixes the changed values with the output.
type biquadForm[F float32 | float64] func(a, b [3]F, s *[4]F, in, out []F)

// directForm1 is the structure "di".
func directForm1[F float32 | float64](a, b [3]F, s *[4]F, in, out []F) {
	in1, in2, out1, out2 := s[0], s[1], s[2], s[3]
	a1, a2, b0, b1, b2 := -a[1], -a[2], b[0], b[1], b[2]
	out = out[:len(in)]
	last := len(in) &^ 1
	for i, x := range in[:last] {
		y := F(in2*b2) + F(in1*b1) + F(x*b0) + F(out2*a2) + F(out1*a1)
		in1, in2, out1, out2 = x, in1, y, out1
		out[i] = y
	}
	if last < len(in) { // FFmpeg has a different order for the last sample of an odd number.
		x := in[last]
		y := F(x*b0) + F(in1*b1) + F(in2*b2) + F(out1*a1) + F(out2*a2)
		in1, in2, out1, out2 = x, in1, y, out1
		out[last] = y
	}
	*s = [4]F{in1, in2, out1, out2}
}

// directForm2 is the structure "dii".
func directForm2[F float32 | float64](a, b [3]F, s *[4]F, in, out []F) {
	w1, w2 := s[0], s[1]
	a1, a2 := -a[1], -a[2]
	out = out[:len(in)]
	for i, x := range in {
		w0 := x + F(a1*w1) + F(a2*w2)
		out[i] = F(b[0]*w0) + F(b[1]*w1) + F(b[2]*w2)
		w1, w2 = w0, w1
	}
	s[0], s[1] = w1, w2
}

// transposedForm1 is the structure "tdi".
func transposedForm1[F float32 | float64](a, b [3]F, s *[4]F, in, out []F) {
	s1, s2, s3, s4 := s[0], s[1], s[2], s[3]
	a1, a2 := -a[1], -a[2]
	out = out[:len(in)]
	for i, x := range in {
		x += s1
		in[i] = x
		out[i] = F(b[0]*x) + s3
		s1, s2, s3, s4 = F(x*a1)+s2, F(x*a2), F(x*b[1])+s4, F(x*b[2])
	}
	*s = [4]F{s1, s2, s3, s4}
}

// transposedForm2 is the structure "tdii".
func transposedForm2[F float32 | float64](a, b [3]F, s *[4]F, in, out []F) {
	w1, w2 := s[0], s[1]
	a1, a2 := -a[1], -a[2]
	out = out[:len(in)]
	for i, x := range in {
		y := F(b[0]*x) + w1
		w1 = F(b[1]*x) + w2 + F(a1*y)
		w2 = F(b[2]*x) + F(a2*y)
		out[i] = y
	}
	s[0], s[1] = w1, w2
}

// latticeForm is the structure "latt". It needs the coefficients from [biquadDesign.lattice].
func latticeForm[F float32 | float64](a, b [3]F, s *[4]F, in, out []F) {
	s0, s1 := s[0], s[1]
	k0, k1 := a[1], a[2]
	out = out[:len(in)]
	for i, x := range in {
		t0 := x - F(k1*s0)
		y := F((F(t0*k1) + s0) * b[2])
		t0 -= F(k0 * s1)
		t1 := F(t0*k0) + s1
		out[i] = y + F(t1*b[1]) + F(t0*b[0])
		s0, s1 = t1, t0
	}
	s[0], s[1] = s0, s1
}

// stateForm is the structure "svf". It needs the coefficients from [biquadDesign.stateVariable].
func stateForm[F float32 | float64](a, b [3]F, s *[4]F, in, out []F) {
	s0, s1 := s[0], s[1]
	out = out[:len(in)]
	for i, x := range in {
		out[i] = F(b[2]*x) + s0
		s0, s1 = F(b[0]*x)+F(a[1]*s0)+s1, F(b[1]*x)+F(a[2]*s0)
	}
	s[0], s[1] = s0, s1
}

// zeroDelayForm is the structure "zdf". It needs the coefficients from [biquadDesign.zeroDelay].
func zeroDelayForm[F float32 | float64](a, m [3]F, s *[4]F, in, out []F) {
	b0, b1 := s[0], s[1]
	out = out[:len(in)]
	for i, x := range in {
		v3 := x - b1
		v1 := F(a[0]*b0) + F(a[1]*v3)
		v2 := b1 + F(a[1]*b0) + F(a[2]*v3)
		b0 = v1 + v1 - b0
		b1 = v2 + v2 - b1
		out[i] = F(m[0]*x) + F(m[1]*v1) + F(m[2]*v2)
	}
	s[0], s[1] = b0, b1
}

// biquadSection filters the samples of one channel.
type biquadSection interface {
	// filter calculates the output samples. The parameters dst and src can be the same memory. If disabled is true, the
	// function updates only the state and copies the samples.
	filter(dst, src []byte, state *biquadState, disabled bool)
	// reverse changes the order of the samples.
	reverse(samples []byte)
}

// section is a [biquadSection] for samples of the type T. It calculates with numbers of the type F.
type section[T int16 | int32 | float32 | float64, F float32 | float64] struct {
	form      biquadForm[F]
	a, b      [3]F
	mix       F // The part of the filtered samples in the output.
	low, high F // The limits of the output.
}

// newSection makes a section.
//
// Parameters:
//   - structure: the name of the structure.
//   - c: the coefficients.
//   - mix: the part of the filtered samples in the output.
//   - low, high: the limits of the output.
func newSection[T int16 | int32 | float32 | float64, F float32 | float64](
	structure biquadStructure, c biquadCoefficients, mix, low, high float64) biquadSection {
	s := &section[T, F]{mix: F(mix), low: F(low), high: F(high), form: map[biquadStructure]biquadForm[F]{
		structureDI: directForm1[F], structureDII: directForm2[F], structureTDI: transposedForm1[F],
		structureTDII: transposedForm2[F], structureLattice: latticeForm[F], structureState: stateForm[F],
		structureZeroDelay: zeroDelayForm[F]}[structure]}
	for i := range s.a {
		s.a[i], s.b[i] = F(c.a[i]), F(c.b[i])
	}
	return s
}

// biquadChunk is the number of samples that a section processes at a time.
const biquadChunk = 512

// filter implements [biquadSection].
func (s *section[T, F]) filter(dst, src []byte, state *biquadState, disabled bool) {
	var inputs, outputs [biquadChunk]F
	var last [4]F
	for i, v := range state {
		last[i] = F(v)
	}
	to, from := avutil.View[T](dst), avutil.View[T](src)
	for len(from) > 0 {
		n := min(len(from), biquadChunk)
		in, out := inputs[:n], outputs[:n]
		for i, x := range from[:n] {
			in[i] = F(x)
		}
		s.form(s.a, s.b, &last, in, out)
		s.finish(to[:n], in, out, disabled)
		to, from = to[n:], from[n:]
	}
	for i, v := range last {
		state[i] = float64(v)
	}
}

// finish mixes the input and the output of a structure, and writes the samples.
//
// Parameters:
//   - dst: the memory for the samples.
//   - in, out: the input and the output of the structure.
//   - disabled: write the input.
func (s *section[T, F]) finish(dst []T, in, out []F, disabled bool) {
	in, out = in[:len(dst)], out[:len(dst)]
	if disabled {
		for i, x := range in {
			dst[i] = T(x)
		}
		return
	}
	wet, dry, low, high := s.mix, 1-s.mix, s.low, s.high
	for i := range dst {
		y := F(out[i]*wet) + F(in[i]*dry)
		if y < low {
			y = low
		} else if y > high {
			y = high
		}
		dst[i] = T(y)
	}
}

// reverse implements [biquadSection].
func (s *section[T, F]) reverse(samples []byte) { slices.Reverse(avutil.View[T](samples)) }
