// Functions for ACELP and CELP speech codecs
// Copyright (c) 2008 Vladimir Voroshilov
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

// Ported to Go from libavcodec/celp_filters.c, libavcodec/acelp_filters.c and libavcodec/acelp_vectors.c in FFmpeg 9.1.

// Package celp contains the parts that many speech codecs have in common. These codecs (CELP, code-excited linear prediction)
// make an excitation from the sum of the excitation before it, delayed by the pitch, and some pulses. A filter with the shape
// of the voice then changes the excitation to sound.
//
// The filters need some samples from before the block. These samples are in the same slice, before the block. Each function
// tells their number.
package celp

import "math"

// The products in this package have an explicit conversion. It prevents a fused operation, which gives a different result.

// Synthesize applies a filter that uses its own last results (an all-pole filter).
//
// Parameters:
//   - out: len(lpc) results from before, and then the space for len(in) results.
//   - in: the input. It can be the same memory as the space for the results.
//   - lpc: the coefficients. The number is even, and at least 4.
func Synthesize(out, in, lpc []float32) {
	order, n := len(lpc), 0
	a, b, c := lpc[0], lpc[1], lpc[2]
	b -= float32(a * a)
	c -= float32(lpc[1] * a)
	c -= float32(a * b)
	for ; n+4 <= len(in); n += 4 {
		// Each group of four results first uses only the results before the group. The factors a, b and c then add the effect of
		// the results in the group. The order of the operations is that of FFmpeg.
		block, past := out[n+order:n+order+4:n+order+4], out[n:n+order]
		s0, s1, s2, s3 := in[n], in[n+1], in[n+2], in[n+3]
		s0 -= float32(lpc[2] * past[order-3])
		s1 -= float32(lpc[2] * past[order-2])
		s2 -= float32(lpc[2] * past[order-1])
		s0 -= float32(lpc[1] * past[order-2])
		s1 -= float32(lpc[1] * past[order-1])
		s0 -= float32(lpc[0] * past[order-1])
		for i := 3; i < order; i++ {
			f, p := lpc[i], past[order-1-i:][:4]
			s0 -= float32(f * p[0])
			s1 -= float32(f * p[1])
			s2 -= float32(f * p[2])
			s3 -= float32(f * p[3])
		}
		block[0] = s0
		block[1] = s1 - float32(a*s0)
		block[2] = s2 - float32(a*s1) - float32(b*s0)
		block[3] = s3 - float32(a*s2) - float32(b*s1) - float32(c*s0)
	}
	for ; n < len(in); n++ {
		v := in[n]
		for i, f := range lpc {
			v -= float32(f * out[n+order-1-i])
		}
		out[n+order] = v
	}
}

// Whiten applies a filter that uses only its input (an all-zero filter). It does the opposite of [Synthesize].
//
// Parameters:
//   - out: the results.
//   - in: len(lpc) samples from before, and then len(out) samples. It is not the same memory as out.
//   - lpc: the coefficients.
func Whiten(out, in, lpc []float32) {
	order := len(lpc)
	for n := range out {
		v, past := in[n+order], in[n:n+order]
		for i, f := range lpc {
			v += float32(f * past[order-1-i])
		}
		out[n] = v
	}
}

// Interpolation describes a filter that reads a signal between two samples.
type Interpolation struct {
	Table []float32 // The right half of the filter.
	Steps int       // The number of positions in one sample.
	Taps  int       // The number of samples at each side.
}

// Apply writes samples from the past of a signal. The samples can be results of the same call.
//
// Parameters:
//   - signal: the signal.
//   - at: the position of the first result. The function also reads Taps-1 samples after the source of each result.
//   - from: the position of the source.
//   - step: the position between two samples. It moves the source to the past.
//   - count: the number of results.
func (f *Interpolation) Apply(signal []float32, at, from, step, count int) {
	for n := range count {
		center, v := from+n, float32(0)
		right, left := signal[center:center+f.Taps], signal[center-f.Taps:center]
		for i, s := range right {
			v += float32(s * f.Table[i*f.Steps+step])
			v += float32(left[f.Taps-1-i] * f.Table[(i+1)*f.Steps-step])
		}
		signal[at+n] = v
	}
}

// Sinc60 is the filter that G.729, AMR and some other codecs use for the pitch. It has six steps.
var Sinc60 = [61]float32{
	0.898529, 0.865051, 0.769257, 0.624054, 0.448639, 0.265289, 0.0959167, -0.0412598, -0.134338, -0.178986, -0.178528,
	-0.142609, -0.0849304, -0.0205078, 0.0369568, 0.0773926, 0.0955200, 0.0912781, 0.0689392, 0.0357056, 0.0, -0.0305481,
	-0.0504150, -0.0570068, -0.0508423, -0.0350037, -0.0141602, 0.00665283, 0.0230713, 0.0323486, 0.0335388, 0.0275879,
	0.0167847, 0.00411987, -0.00747681, -0.0156860, -0.0193481, -0.0183716, -0.0137634, -0.00704956, 0.0, 0.00582886,
	0.00939941, 0.0103760, 0.00903320, 0.00604248, 0.00238037, -0.00109863, -0.00366211, -0.00497437, -0.00503540,
	-0.00402832, -0.00241089, -0.000579834, 0.00103760, 0.00222778, 0.00277710, 0.00271606, 0.00213623, 0.00115967, 0,
}

// SecondOrder is a filter with two zeros and two poles.
type SecondOrder struct {
	Zeros, Poles [2]float32
	Gain         float32
}

// Apply filters a block of samples.
//
// Parameters:
//   - dst: the results. It can be the same memory as src.
//   - src: the samples.
//   - state: the state of the filter.
func (f *SecondOrder) Apply(dst, src []float32, state *[2]float32) {
	s0, s1 := state[0], state[1]
	for i, v := range src {
		v = float32(f.Gain*v) - float32(f.Poles[0]*s0) - float32(f.Poles[1]*s1)
		dst[i] = v + float32(f.Zeros[0]*s0) + float32(f.Zeros[1]*s1)
		s0, s1 = v, s0
	}
	state[0], state[1] = s0, s1
}

// CompensateTilt subtracts a part of the last sample from each sample.
//
// Parameters:
//   - samples: the samples.
//   - tilt: the factor.
//   - last: the last sample before the block. The function replaces it.
func CompensateTilt(samples []float32, tilt float32, last *float32) {
	before := *last
	*last = samples[len(samples)-1]
	for i, v := range samples {
		samples[i] = v - float32(tilt*before)
		before = v
	}
}

// Dot returns the sum of the products of two blocks. Its result for a block and itself is the energy of the block.
//
// Parameters:
//   - a, b: the blocks. The function uses len(a) numbers.
func Dot(a, b []float32) float32 {
	b = b[:len(a)]
	sum := float32(0)
	for i, v := range a {
		sum += float32(v * b[i])
	}
	return sum
}

// Correlate compares a block with a signal at some distances. It calculates four results at the same time, because each step of a
// sum must wait for the step before it.
//
// Parameters:
//   - dst: the results of [Dot]. The number i is for the distance i.
//   - block: the block.
//   - signal: len(dst)-1 samples from before, and then the samples at the distance 0.
func Correlate(dst, block, signal []float32) {
	zero, k := len(dst)-1, 0
	for ; k+4 <= len(dst); k += 4 {
		var s0, s1, s2, s3 float32
		past := signal[zero-k-3:][:len(block)+3]
		for i, v := range block {
			p := past[i:][:4]
			s0 += float32(v * p[3])
			s1 += float32(v * p[2])
			s2 += float32(v * p[1])
			s3 += float32(v * p[0])
		}
		dst[k], dst[k+1], dst[k+2], dst[k+3] = s0, s1, s2, s3
	}
	for ; k < len(dst); k++ {
		dst[k] = Dot(block, signal[zero-k:])
	}
}

// Mix calculates the weighted sum of two blocks. The blocks can be the same memory.
//
// Parameters:
//   - dst: the result. It has the length of the blocks.
//   - a, b: the blocks.
//   - weightA, weightB: the factors.
func Mix(dst, a, b []float32, weightA, weightB float32) {
	a, b = a[:len(dst)], b[:len(dst)]
	for i := range dst {
		dst[i] = float32(weightA*a[i]) + float32(weightB*b[i])
	}
}

// SetEnergy changes the volume of a block.
//
// Parameters:
//   - samples: the block.
//   - energy: the necessary energy. Refer to [Dot].
func SetEnergy(samples []float32, energy float32) {
	factor := Dot(samples, samples)
	if factor != 0 {
		factor = float32(math.Sqrt(float64(energy / factor)))
	}
	for i := range samples {
		samples[i] *= factor
	}
}

// FollowEnergy changes the volume of a block slowly to the necessary energy.
//
// Parameters:
//   - samples: the block.
//   - energy: the necessary energy. Refer to [Dot].
//   - alpha: the part of the last volume that stays after each sample.
//   - volume: the volume after the last block.
func FollowEnergy(samples []float32, energy, alpha float32, volume *float32) {
	target := float32(1)
	if present := Dot(samples, samples); present != 0 {
		target = float32(math.Sqrt(float64(energy / present)))
	}
	target = float32(float64(target) * (1 - float64(alpha)))
	v := *volume
	for i := range samples {
		v = float32(alpha*v) + target
		samples[i] *= v
	}
	*volume = v
}

// AddTurned adds a pattern to a block. The pattern turns around: its end comes at the start of the block.
//
// Parameters:
//   - dst: the sum. It can be the same memory as src.
//   - src: the block.
//   - pattern: the pattern, with the same length.
//   - turn: the position in the block for the start of the pattern.
//   - factor: the factor for the pattern.
func AddTurned(dst, src, pattern []float32, turn int, factor float32) {
	for i, v := range src[:turn] {
		dst[i] = v + float32(factor*pattern[len(src)+i-turn])
	}
	for i := turn; i < len(src); i++ {
		dst[i] = src[i] + float32(factor*pattern[i-turn])
	}
}

// Clip limits a number. If the number is not valid, the result is high, as in FFmpeg.
//
// Parameters:
//   - v: the number.
//   - low, high: the limits.
func Clip(v, low, high float32) float32 {
	if !(v < high) {
		v = high
	}
	if !(v > low) {
		v = low
	}
	return v
}
