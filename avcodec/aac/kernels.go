// Hot functions of the AAC extensions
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

import "github.com/avsuite-go/ffmpeg/internal/kernel"

// These are the tables of the hot functions. Refer to the plain functions.
var (
	foldFloat     = kernel.New(foldInput[float32])
	foldFixed     = kernel.New(foldInput[int32])
	spreadFloat   = kernel.New(spreadOutput[float32])
	spreadFixed   = kernel.New(spreadOutput[int32])
	generateFloat = kernel.New(generateBand)
	noiseFloat    = kernel.New(mixNoise)
	squaresFloat  = kernel.New(addSquares[float32])
	allPassFloat  = kernel.New(filterAllPass[float32])
	mixFloat      = kernel.New(mixGains[float32])
)

// signalKernels contains the best hot functions for a type of samples.
type signalKernels[T number] struct {
	fold       func(dst *[64]T, src, window *[320]T)
	spread     func(dst, v, window []T)
	addSquares func(power *[stereoColumns]T, row *hybridRow[T])
	allPass    func(out *hybridRow[T], in [][2]T, links *delayLinks[T], turns *allPassTurns[T], gains *[stereoColumns]T)
	mix        func(left, right [][2]T, gains, steps *[4]T)
}

// kernelsFor returns the best hot functions for a type of samples.
func kernelsFor[T number]() signalKernels[T] {
	var best any
	if isFixed[T]() {
		best = signalKernels[int32]{
			foldFixed.Best, spreadFixed.Best, addSquares[int32], filterAllPass[int32], mixGains[int32],
		}
	} else {
		best = signalKernels[float32]{foldFloat.Best, spreadFloat.Best, squaresFloat.Best, allPassFloat.Best, mixFloat.Best}
	}
	return best.(signalKernels[T])
}

// foldInput multiplies samples in the opposite order by the window and adds the five parts of the result.
//
// Parameters:
//   - dst: the output.
//   - src: the samples.
//   - window: the window.
func foldInput[T number](dst *[64]T, src, window *[320]T) {
	for i := range dst {
		last := len(src) - 1 - i
		sum := product(src[last], window[i], 31)
		for j := 64; j < len(src); j += 64 {
			sum += product(src[last-j], window[i+j], 31)
		}
		dst[i] = sum
	}
}

// spreadOutput makes the output samples of the synthesis from ten parts of its memory.
//
// Parameters:
//   - dst: the output.
//   - v: the memory.
//   - window: the window.
func spreadOutput[T number](dst, v, window []T) {
	n := len(dst)
	for i := range dst {
		sum := product(v[i], window[i], 31)
		sum += product(v[3*n+i], window[n+i], 31)
		for part := 1; part < 5; part++ {
			sum += product(v[4*n*part+i], window[2*n*part+i], 31)
			sum += product(v[4*n*part+3*n+i], window[2*n*part+n+i], 31)
		}
		dst[i] = sum
	}
}

// generateBand calculates a high band from the samples of a low band at three times.
//
// Parameters:
//   - dst: the output.
//   - src: the input. It has two samples more than the output, at the start.
//   - factors: the complex factors for the first and the second time.
func generateBand(dst, src [][2]float32, factors [4]float32) {
	a, b, c, d := factors[0], factors[1], factors[2], factors[3]
	for i := range dst {
		x, y, z := src[i], src[i+1], src[i+2]
		dst[i] = [2]float32{
			float32(x[0]*a) - float32(x[1]*b) + float32(y[0]*c) - float32(y[1]*d) + z[0],
			float32(x[1]*a) + float32(x[0]*b) + float32(y[1]*c) + float32(y[0]*d) + z[1],
		}
	}
}

// mixNoise adds a sine or noise to each band.
//
// Parameters:
//   - dst: the samples of the bands at one time.
//   - sines: the levels of the sines, or 0 for bands with noise.
//   - noise: the levels of the noise.
//   - random: the random numbers for the noise.
//   - phase: the phase of the sines. The imaginary part has a different sign in each second band.
func mixNoise(dst [][2]float32, sines, noise []float32, random [][2]float32, phase [2]float32) {
	for i := range dst {
		v, factor := phase, sines[i]
		if factor == 0 {
			v, factor = random[i], noise[i]
		}
		dst[i][0] += float32(factor * v[0])
		dst[i][1] += float32(factor * v[1])
		phase[1] = -phase[1]
	}
}
