//go:build goexperiment.simd

// AVX2 versions of the hot functions of the AAC extensions
// Copyright (c) 2008-2009 Robert Swain ( rob opendot cl )
// Copyright (c) 2009-2010 Alex Converse <alex.converse@gmail.com>
// Copyright (c) 2013 MIPS Technologies, Inc., California.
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

// Ported to Go from libavcodec/sbrdsp_template.c, libavcodec/sbrdsp.c, libavcodec/aacsbr_template.c and
// libavcodec/aacpsdsp_template.c in FFmpeg 9.1.

package aac

import (
	"simd/archsimd"
	"unsafe"
)

func init() {
	supported := archsimd.X86.AVX2()
	foldFloat.Add("avx2", foldFloatAVX2, supported)
	foldFixed.Add("avx2", foldFixedAVX2, supported)
	spreadFloat.Add("avx2", spreadFloatAVX2, supported)
	spreadFixed.Add("avx2", spreadFixedAVX2, supported)
	generateFloat.Add("avx2", generateAVX2, supported)
	noiseFloat.Add("avx2", mixNoiseAVX2, supported)
	squaresFloat.Add("avx2", addSquaresAVX2, supported)
	allPassFloat.Add("avx2", filterAllPassAVX2, supported)
	mixFloat.Add("avx2", mixGainsAVX2, supported)
}

// These are the orders of the elements in vectors, and the signs of complex numbers.
var (
	reversed     = [8]uint32{7, 6, 5, 4, 3, 2, 1, 0}
	pairsInOrder = [8]uint32{0, 1, 4, 5, 2, 3, 6, 7}
	eachTwice    = [8]uint32{0, 0, 1, 1, 2, 2, 3, 3}
	oddParts     = [8]int32{0, -1, 0, -1, 0, -1, 0, -1}
	complexSigns = [8]float32{-1, 1, -1, 1, -1, 1, -1, 1}
)

// floats returns the real and imaginary parts of complex numbers as one slice.
//
// Parameters:
//   - v: the complex numbers.
func floats(v [][2]float32) []float32 { return unsafe.Slice(&v[0][0], 2*len(v)) }

// productInt32 returns the products of numbers with 31 bits after the point. Refer to [product].
//
// Parameters:
//   - a, b: the factors.
func productInt32(a, b archsimd.Int32x8) archsimd.Int32x8 {
	half := archsimd.BroadcastInt64x4(1 << 30)
	odd := a.PermuteScalarsGrouped(1, 1, 3, 3).MulWidenEven(b.PermuteScalarsGrouped(1, 1, 3, 3))
	low := a.MulWidenEven(b).Add(half).AsUint64x4().ShiftAllRight(31)
	high := odd.Add(half).AsUint64x4().ShiftAllLeft(1)
	return high.AsInt32x8().IfElse(archsimd.LoadInt32x8Array(&oddParts).ToMask(), low.AsInt32x8())
}

// foldFloatAVX2 is the AVX2 version of foldInput.
//
// Parameters: refer to foldInput.
func foldFloatAVX2(dst *[64]float32, src, window *[320]float32) {
	reverse := archsimd.LoadUint32x8Array(&reversed)
	for i := 0; i < len(dst); i += 8 {
		sum := archsimd.LoadFloat32x8(src[312-i:]).Permute(reverse).Mul(archsimd.LoadFloat32x8(window[i:]))
		for j := 64; j < len(src); j += 64 {
			sum = sum.Add(archsimd.LoadFloat32x8(src[312-i-j:]).Permute(reverse).Mul(archsimd.LoadFloat32x8(window[i+j:])))
		}
		sum.Store(dst[i:])
	}
	archsimd.ClearAVXUpperBits()
}

// foldFixedAVX2 is the AVX2 version of foldInput for fixed-point numbers.
//
// Parameters: refer to foldInput.
func foldFixedAVX2(dst *[64]int32, src, window *[320]int32) {
	reverse := archsimd.LoadUint32x8Array(&reversed)
	for i := 0; i < len(dst); i += 8 {
		var sum archsimd.Int32x8
		for j := 0; j < len(src); j += 64 {
			sum = sum.Add(productInt32(archsimd.LoadInt32x8(src[312-i-j:]).Permute(reverse), archsimd.LoadInt32x8(window[i+j:])))
		}
		sum.Store(dst[i:])
	}
	archsimd.ClearAVXUpperBits()
}

// spreadFloatAVX2 is the AVX2 version of spreadOutput.
//
// Parameters: refer to spreadOutput.
func spreadFloatAVX2(dst, v, window []float32) {
	n := len(dst)
	for i := 0; i < n; i += 8 {
		sum := archsimd.LoadFloat32x8(v[i:]).Mul(archsimd.LoadFloat32x8(window[i:]))
		sum = sum.Add(archsimd.LoadFloat32x8(v[3*n+i:]).Mul(archsimd.LoadFloat32x8(window[n+i:])))
		for part := 1; part < 5; part++ {
			sum = sum.Add(archsimd.LoadFloat32x8(v[4*n*part+i:]).Mul(archsimd.LoadFloat32x8(window[2*n*part+i:])))
			sum = sum.Add(archsimd.LoadFloat32x8(v[4*n*part+3*n+i:]).Mul(archsimd.LoadFloat32x8(window[2*n*part+n+i:])))
		}
		sum.Store(dst[i:])
	}
	archsimd.ClearAVXUpperBits()
}

// spreadFixedAVX2 is the AVX2 version of spreadOutput for fixed-point numbers.
//
// Parameters: refer to spreadOutput.
func spreadFixedAVX2(dst, v, window []int32) {
	n := len(dst)
	for i := 0; i < n; i += 8 {
		var sum archsimd.Int32x8
		for part := range 5 {
			first := productInt32(archsimd.LoadInt32x8(v[4*n*part+i:]), archsimd.LoadInt32x8(window[2*n*part+i:]))
			second := productInt32(archsimd.LoadInt32x8(v[4*n*part+3*n+i:]), archsimd.LoadInt32x8(window[2*n*part+n+i:]))
			sum = sum.Add(first).Add(second)
		}
		sum.Store(dst[i:])
	}
	archsimd.ClearAVXUpperBits()
}

// generateAVX2 is the AVX2 version of generateBand.
//
// Parameters: refer to generateBand.
func generateAVX2(dst, src [][2]float32, factors [4]float32) {
	signs := archsimd.LoadFloat32x8Array(&complexSigns)
	a, b := archsimd.BroadcastFloat32x8(factors[0]), archsimd.BroadcastFloat32x8(factors[1]).Mul(signs)
	c, d := archsimd.BroadcastFloat32x8(factors[2]), archsimd.BroadcastFloat32x8(factors[3]).Mul(signs)
	i := 0
	for ; i+4 <= len(dst); i += 4 {
		in := floats(src[i : i+6])
		x, y, z := archsimd.LoadFloat32x8(in), archsimd.LoadFloat32x8(in[2:]), archsimd.LoadFloat32x8(in[4:])
		sum := x.Mul(a).Add(x.ConcatPermuteScalarsGrouped(1, 0, 7, 6, x).Mul(b))
		sum = sum.Add(y.Mul(c)).Add(y.ConcatPermuteScalarsGrouped(1, 0, 7, 6, y).Mul(d))
		sum.Add(z).Store(floats(dst[i : i+4]))
	}
	archsimd.ClearAVXUpperBits()
	generateBand(dst[i:], src[i:], factors)
}

// mixNoiseAVX2 is the AVX2 version of mixNoise.
//
// Parameters: refer to mixNoise.
func mixNoiseAVX2(dst [][2]float32, sines, noise []float32, random [][2]float32, phase [2]float32) {
	twice, zero := archsimd.LoadUint32x8Array(&eachTwice), archsimd.Float32x8{}
	re, im := phase[0], phase[1]
	phases := archsimd.LoadFloat32x8Array(&[8]float32{re, im, re, -im, re, im, re, -im})
	i := 0
	for ; i+4 <= len(dst); i += 4 {
		out := floats(dst[i : i+4])
		sine := zero.SetLo(archsimd.LoadFloat32x4(sines[i:])).Permute(twice)
		level := zero.SetLo(archsimd.LoadFloat32x4(noise[i:])).Permute(twice)
		isNoise := sine.Equal(zero)
		added := level.Mul(archsimd.LoadFloat32x8(floats(random[i:i+4]))).IfElse(isNoise, sine.Mul(phases))
		archsimd.LoadFloat32x8(out).Add(added).Store(out)
	}
	archsimd.ClearAVXUpperBits()
	mixNoise(dst[i:], sines[i:], noise[i:], random[i:], phase)
}

// addSquaresAVX2 is the AVX2 version of addSquares.
//
// Parameters: refer to addSquares.
func addSquaresAVX2(power *[stereoColumns]float32, row *hybridRow[float32]) {
	order := archsimd.LoadUint32x8Array(&pairsInOrder)
	in := floats(row[:])
	for i := 0; i < len(power); i += 8 {
		a, b := archsimd.LoadFloat32x8(in[2*i:]), archsimd.LoadFloat32x8(in[2*i+8:])
		sums := a.Mul(a).ConcatAddPairsGrouped(b.Mul(b)).Permute(order)
		archsimd.LoadFloat32x8(power[i:]).Add(sums).Store(power[i:])
	}
	archsimd.ClearAVXUpperBits()
}

// turn multiplies two complex numbers by the same factor.
//
// Parameters:
//   - v: the complex numbers.
//   - real, imaginary: the factor. The imaginary part has the signs from complexSigns.
func turn(v, real, imaginary archsimd.Float32x4) archsimd.Float32x4 {
	return v.Mul(real).Add(v.ConcatPermuteScalars(1, 0, 7, 6, v).Mul(imaginary))
}

// filterAllPassAVX2 is the AVX2 version of filterAllPass. The shortest delay is three samples, thus it calculates two samples
// at a time.
//
// Parameters: refer to filterAllPass.
func filterAllPassAVX2(out *hybridRow[float32], in [][2]float32, links *delayLinks[float32], turns *allPassTurns[float32],
	gains *[stereoColumns]float32,
) {
	signs := archsimd.LoadFloat32x4(complexSigns[:])
	phaseRe, phaseIm := archsimd.BroadcastFloat32x4(turns.phase[0]), archsimd.BroadcastFloat32x4(turns.phase[1]).Mul(signs)
	var real, imaginary, strengths [filterLinks]archsimd.Float32x4
	for i, v := range turns.fractional {
		real[i], imaginary[i] = archsimd.BroadcastFloat32x4(v[0]), archsimd.BroadcastFloat32x4(v[1]).Mul(signs)
		strengths[i] = archsimd.BroadcastFloat32x4(turns.strengths[i])
	}
	source, target := floats(in[:stereoColumns]), floats(out[:])
	first, second, third := floats(links[0][:]), floats(links[1][:]), floats(links[2][:])
	for time := 0; time < stereoColumns; time += 2 {
		v := turn(archsimd.LoadFloat32x4(source[2*time:]), phaseRe, phaseIm)
		for i, link := range [filterLinks][]float32{first, second, third} {
			last := v
			v = turn(archsimd.LoadFloat32x4(link[2*(time+2-i):]), real[i], imaginary[i]).Sub(strengths[i].Mul(last))
			last.Add(strengths[i].Mul(v)).Store(link[2*(time+maxLinkDelay):])
		}
		gain := archsimd.LoadFloat32x4Array(&[4]float32{gains[time], gains[time], gains[time+1], gains[time+1]})
		v.Mul(gain).Store(target[2*time:])
	}
	archsimd.ClearAVXUpperBits()
}

// mixGainsAVX2 is the AVX2 version of mixGains.
//
// Parameters: refer to mixGains.
func mixGainsAVX2(left, right [][2]float32, gains, steps *[4]float32) {
	// Each vector contains a gain for the first channel two times, and then a gain for the second channel two times.
	double := func(v *[4]float32, i int) archsimd.Float32x4 {
		return archsimd.LoadFloat32x4Array(&[4]float32{v[i], v[i], v[i+1], v[i+1]})
	}
	gain, change := double(gains, 0), double(steps, 0)
	otherGain, otherChange := double(gains, 2), double(steps, 2)
	i := 0
	for ; i+2 <= len(left); i += 2 {
		a, b := floats(left[i:i+2]), floats(right[i:i+2])
		x, y := archsimd.LoadFloat32x4(a), archsimd.LoadFloat32x4(b)
		gain, otherGain = gain.Add(change), otherGain.Add(otherChange)
		now := x.ConcatPermuteScalars(0, 1, 4, 5, x).Mul(gain).Add(y.ConcatPermuteScalars(0, 1, 4, 5, y).Mul(otherGain))
		gain, otherGain = gain.Add(change), otherGain.Add(otherChange)
		next := x.ConcatPermuteScalars(2, 3, 6, 7, x).Mul(gain).Add(y.ConcatPermuteScalars(2, 3, 6, 7, y).Mul(otherGain))
		now.ConcatPermuteScalars(0, 1, 4, 5, next).Store(a)
		now.ConcatPermuteScalars(2, 3, 6, 7, next).Store(b)
	}
	if i < len(left) {
		gains[0], gains[1], gains[2], gains[3] = gain.GetElem(0), gain.GetElem(2), otherGain.GetElem(0), otherGain.GetElem(2)
	}
	archsimd.ClearAVXUpperBits()
	mixGains(left[i:], right[i:], gains, steps)
}
