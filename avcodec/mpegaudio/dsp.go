// Discrete cosine transform for 32 frequency bands
// Copyright (c) 2001, 2002 Fabrice Bellard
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

// Ported to Go from libavcodec/dct32_template.c, libavcodec/mpegaudiodsp.c and libavcodec/mpegaudiodsp_template.c in FFmpeg 9.1.

package mpegaudio

import (
	"math"

	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/kernel"
)

// number is the type of the numbers in the decoder: floating-point numbers, or fixed-point numbers.
//
// The compiler makes one version of each generic function for each type. In a version, the result of isFixed is constant,
// thus the compiler removes the code for the other type.
type number interface{ float32 | int32 }

// output is the type of the output samples.
type output interface{ float32 | int16 }

// functions contains the parts of the decoder that are different for the types of the numbers. The functions that need the
// most time are in kernel tables.
type functions[T number, O output] struct {
	format  avutil.SampleFormat
	factors *[15][3]int64 // Refer to [expand].

	// powers contains v^(4/3) * 2^(exponent/4) for the exponent and the value v.
	powers *[512][16]T
	// intensity contains the factors of the left and the right channel for intensity stereo. lowIntensity is the same for low
	// sample rates, with the type of the scale factors as the first index.
	intensity    *[2][16]T
	lowIntensity *[2][2][16]T
	// windows contains the windows of the inverse transform for each type of block. The last 4 are for the odd bands. In a
	// window for long blocks, the second half is for the memory of the next block.
	windows *[8][36]T
	alias   *[8][4]T // Refer to [granule.removeAlias].

	// transform calculates the discrete cosine transform of the samples of all bands. It writes to the first 32 numbers of dst.
	transform func(dst *[bands + 512]T, src *[bands]T)
	// window makes 32 samples from the memory of the synthesis filter.
	window func(dst *[bands]O, buffer *[bands + 512]T, r *rounding)
}

// These are the functions for the two types.
var (
	floatFunctions = functions[float32, float32]{
		avutil.SampleFloatPlanar, &expandFactors, &floatPowers, &floatIntensity, &floatLowIntensity, &floatWindows, &floatAlias,
		transform[float32], func(dst *[bands]float32, buffer *[bands + 512]float32, _ *rounding) { floatWindow.Best(dst, buffer) },
	}
	fixedFunctions = functions[int32, int16]{
		avutil.SampleS16Planar, &factors, &fixedPowers, &fixedIntensity, &fixedLowIntensity, &fixedWindows, &fixedAlias,
		transform[int32], fixedWindow,
	}
)

// floatWindow makes 32 samples from the memory of the synthesis filter.
//
// Parameters:
//   - dst: the samples.
//   - buffer: the memory, which starts at the last block.
var floatWindow = kernel.New(floatWindowPlain)

// isFixed tells if T is the type of fixed-point numbers.
func isFixed[T number]() bool {
	v := T(1)
	return v/2 == 0
}

// scale returns a product. For fixed-point numbers, y has 32 bits after the point, and x*s must fit in 32 bits.
//
// Parameters:
//   - x: the number.
//   - y: a factor from [factor].
//   - s: a second factor, which is a power of two or 1.
func scale[T number](x, y, s T) T {
	if isFixed[T]() {
		return T(int64(x*s) * int64(y) >> 32)
	}
	return T(T(s*y) * x)
}

// scaleLong is the same as [scale] for a factor that has fractionBits bits after the point.
//
// Parameters:
//   - x: the number.
//   - y: a factor from [longFactor].
func scaleLong[T number](x, y T) T {
	if isFixed[T]() {
		return T(int64(x) * int64(y) >> fractionBits)
	}
	return T(y * x)
}

// half returns one half of a number.
//
// Parameters:
//   - x: the number.
func half[T number](x T) T {
	if isFixed[T]() {
		return T(int32(x) >> 1)
	}
	return T(x / 2)
}

// factor returns a constant for [scale].
//
// Parameters:
//   - v: the value. Its absolute value must be smaller than 0.5.
func factor[T number](v float64) T {
	if isFixed[T]() {
		return T(int64(float64(v*(1<<32)) + 0.5))
	}
	return T(v)
}

// longFactor returns a constant for [scaleLong].
//
// Parameters:
//   - v: the value. It must be positive.
func longFactor[T number](v float64) T {
	if isFixed[T]() {
		return T(int64(float64(v*one) + 0.5))
	}
	return T(v)
}

// butterfly returns the sum of two numbers and their difference with a factor.
//
// Parameters:
//   - a, b: the numbers.
//   - y, s: the factors for scale.
func butterfly[T number](a, b, y, s T) (sum, difference T) { return a + b, scale(a-b, y, s) }

// transform is the plain version of [functions.transform]. It is a fast algorithm that B. G. Lee described. The names of the
// factors are those of FFmpeg: c0x3 is 1/(2*cos((2*3+1)*pi/64)), and the next number divides the angle by 2 less.
func transform[T number](dst *[bands + 512]T, src *[bands]T) {
	var (
		c0x0  = factor[T](0.50060299823519630134 / 2)
		c0x1  = factor[T](0.50547095989754365998 / 2)
		c0x2  = factor[T](0.51544730992262454697 / 2)
		c0x3  = factor[T](0.53104259108978417447 / 2)
		c0x4  = factor[T](0.55310389603444452782 / 2)
		c0x5  = factor[T](0.58293496820613387367 / 2)
		c0x6  = factor[T](0.62250412303566481615 / 2)
		c0x7  = factor[T](0.67480834145500574602 / 2)
		c0x8  = factor[T](0.74453627100229844977 / 2)
		c0x9  = factor[T](0.83934964541552703873 / 2)
		c0x10 = factor[T](0.97256823786196069369 / 2)
		c0x11 = factor[T](1.16943993343288495515 / 4)
		c0x12 = factor[T](1.48416461631416627724 / 4)
		c0x13 = factor[T](2.05778100995341155085 / 8)
		c0x14 = factor[T](3.40760841846871878570 / 8)
		c0x15 = factor[T](10.19000812354805681150 / 32)
		c1x0  = factor[T](0.50241928618815570551 / 2)
		c1x1  = factor[T](0.52249861493968888062 / 2)
		c1x2  = factor[T](0.56694403481635770368 / 2)
		c1x3  = factor[T](0.64682178335999012954 / 2)
		c1x4  = factor[T](0.78815462345125022473 / 2)
		c1x5  = factor[T](1.06067768599034747134 / 4)
		c1x6  = factor[T](1.72244709823833392782 / 4)
		c1x7  = factor[T](5.10114861868916385802 / 16)
		c2x0  = factor[T](0.50979557910415916894 / 2)
		c2x1  = factor[T](0.60134488693504528054 / 2)
		c2x2  = factor[T](0.89997622313641570463 / 2)
		c2x3  = factor[T](2.56291544774150617881 / 8)
		c3x0  = factor[T](0.54119610014619698439 / 2)
		c3x1  = factor[T](1.30656296487637652785 / 4)
		c4x0  = factor[T](math.Sqrt2 / 2 / 2)
	)
	var v [bands]T
	// Pass 1.
	v[0], v[31] = butterfly(src[0], src[31], c0x0, 2)
	v[15], v[16] = butterfly(src[15], src[16], c0x15, 32)
	// Pass 2.
	v[0], v[15] = butterfly(v[0], v[15], c1x0, 2)
	v[16], v[31] = butterfly(v[16], v[31], -c1x0, 2)
	// Pass 1.
	v[7], v[24] = butterfly(src[7], src[24], c0x7, 2)
	v[8], v[23] = butterfly(src[8], src[23], c0x8, 2)
	// Pass 2.
	v[7], v[8] = butterfly(v[7], v[8], c1x7, 16)
	v[23], v[24] = butterfly(v[23], v[24], -c1x7, 16)
	// Pass 3.
	v[0], v[7] = butterfly(v[0], v[7], c2x0, 2)
	v[8], v[15] = butterfly(v[8], v[15], -c2x0, 2)
	v[16], v[23] = butterfly(v[16], v[23], c2x0, 2)
	v[24], v[31] = butterfly(v[24], v[31], -c2x0, 2)
	// Pass 1.
	v[3], v[28] = butterfly(src[3], src[28], c0x3, 2)
	v[12], v[19] = butterfly(src[12], src[19], c0x12, 4)
	// Pass 2.
	v[3], v[12] = butterfly(v[3], v[12], c1x3, 2)
	v[19], v[28] = butterfly(v[19], v[28], -c1x3, 2)
	// Pass 1.
	v[4], v[27] = butterfly(src[4], src[27], c0x4, 2)
	v[11], v[20] = butterfly(src[11], src[20], c0x11, 4)
	// Pass 2.
	v[4], v[11] = butterfly(v[4], v[11], c1x4, 2)
	v[20], v[27] = butterfly(v[20], v[27], -c1x4, 2)
	// Pass 3.
	v[3], v[4] = butterfly(v[3], v[4], c2x3, 8)
	v[11], v[12] = butterfly(v[11], v[12], -c2x3, 8)
	v[19], v[20] = butterfly(v[19], v[20], c2x3, 8)
	v[27], v[28] = butterfly(v[27], v[28], -c2x3, 8)
	// Pass 4.
	v[0], v[3] = butterfly(v[0], v[3], c3x0, 2)
	v[4], v[7] = butterfly(v[4], v[7], -c3x0, 2)
	v[8], v[11] = butterfly(v[8], v[11], c3x0, 2)
	v[12], v[15] = butterfly(v[12], v[15], -c3x0, 2)
	v[16], v[19] = butterfly(v[16], v[19], c3x0, 2)
	v[20], v[23] = butterfly(v[20], v[23], -c3x0, 2)
	v[24], v[27] = butterfly(v[24], v[27], c3x0, 2)
	v[28], v[31] = butterfly(v[28], v[31], -c3x0, 2)
	// Pass 1.
	v[1], v[30] = butterfly(src[1], src[30], c0x1, 2)
	v[14], v[17] = butterfly(src[14], src[17], c0x14, 8)
	// Pass 2.
	v[1], v[14] = butterfly(v[1], v[14], c1x1, 2)
	v[17], v[30] = butterfly(v[17], v[30], -c1x1, 2)
	// Pass 1.
	v[6], v[25] = butterfly(src[6], src[25], c0x6, 2)
	v[9], v[22] = butterfly(src[9], src[22], c0x9, 2)
	// Pass 2.
	v[6], v[9] = butterfly(v[6], v[9], c1x6, 4)
	v[22], v[25] = butterfly(v[22], v[25], -c1x6, 4)
	// Pass 3.
	v[1], v[6] = butterfly(v[1], v[6], c2x1, 2)
	v[9], v[14] = butterfly(v[9], v[14], -c2x1, 2)
	v[17], v[22] = butterfly(v[17], v[22], c2x1, 2)
	v[25], v[30] = butterfly(v[25], v[30], -c2x1, 2)
	// Pass 1.
	v[2], v[29] = butterfly(src[2], src[29], c0x2, 2)
	v[13], v[18] = butterfly(src[13], src[18], c0x13, 8)
	// Pass 2.
	v[2], v[13] = butterfly(v[2], v[13], c1x2, 2)
	v[18], v[29] = butterfly(v[18], v[29], -c1x2, 2)
	// Pass 1.
	v[5], v[26] = butterfly(src[5], src[26], c0x5, 2)
	v[10], v[21] = butterfly(src[10], src[21], c0x10, 2)
	// Pass 2.
	v[5], v[10] = butterfly(v[5], v[10], c1x5, 4)
	v[21], v[26] = butterfly(v[21], v[26], -c1x5, 4)
	// Pass 3.
	v[2], v[5] = butterfly(v[2], v[5], c2x2, 2)
	v[10], v[13] = butterfly(v[10], v[13], -c2x2, 2)
	v[18], v[21] = butterfly(v[18], v[21], c2x2, 2)
	v[26], v[29] = butterfly(v[26], v[29], -c2x2, 2)
	// Pass 4.
	v[1], v[2] = butterfly(v[1], v[2], c3x1, 4)
	v[5], v[6] = butterfly(v[5], v[6], -c3x1, 4)
	v[9], v[10] = butterfly(v[9], v[10], c3x1, 4)
	v[13], v[14] = butterfly(v[13], v[14], -c3x1, 4)
	v[17], v[18] = butterfly(v[17], v[18], c3x1, 4)
	v[21], v[22] = butterfly(v[21], v[22], -c3x1, 4)
	v[25], v[26] = butterfly(v[25], v[26], c3x1, 4)
	v[29], v[30] = butterfly(v[29], v[30], -c3x1, 4)
	// Pass 5.
	v[0], v[1] = butterfly(v[0], v[1], c4x0, 2)
	v[2], v[3] = butterfly(v[2], v[3], -c4x0, 2)
	v[2] += v[3]
	v[4], v[5] = butterfly(v[4], v[5], c4x0, 2)
	v[6], v[7] = butterfly(v[6], v[7], -c4x0, 2)
	v[6] += v[7]
	v[4] += v[6]
	v[6] += v[5]
	v[5] += v[7]
	v[8], v[9] = butterfly(v[8], v[9], c4x0, 2)
	v[10], v[11] = butterfly(v[10], v[11], -c4x0, 2)
	v[10] += v[11]
	v[12], v[13] = butterfly(v[12], v[13], c4x0, 2)
	v[14], v[15] = butterfly(v[14], v[15], -c4x0, 2)
	v[14] += v[15]
	v[12] += v[14]
	v[14] += v[13]
	v[13] += v[15]
	v[16], v[17] = butterfly(v[16], v[17], c4x0, 2)
	v[18], v[19] = butterfly(v[18], v[19], -c4x0, 2)
	v[18] += v[19]
	v[20], v[21] = butterfly(v[20], v[21], c4x0, 2)
	v[22], v[23] = butterfly(v[22], v[23], -c4x0, 2)
	v[22] += v[23]
	v[20] += v[22]
	v[22] += v[21]
	v[21] += v[23]
	v[24], v[25] = butterfly(v[24], v[25], c4x0, 2)
	v[26], v[27] = butterfly(v[26], v[27], -c4x0, 2)
	v[26] += v[27]
	v[28], v[29] = butterfly(v[28], v[29], c4x0, 2)
	v[30], v[31] = butterfly(v[30], v[31], -c4x0, 2)
	v[30] += v[31]
	v[28] += v[30]
	v[30] += v[29]
	v[29] += v[31]
	// Pass 6.
	v[8] += v[12]
	v[12] += v[10]
	v[10] += v[14]
	v[14] += v[9]
	v[9] += v[13]
	v[13] += v[11]
	v[11] += v[15]
	dst[0] = v[0]
	dst[16] = v[1]
	dst[8] = v[2]
	dst[24] = v[3]
	dst[4] = v[4]
	dst[20] = v[5]
	dst[12] = v[6]
	dst[28] = v[7]
	dst[2] = v[8]
	dst[18] = v[9]
	dst[10] = v[10]
	dst[26] = v[11]
	dst[6] = v[12]
	dst[22] = v[13]
	dst[14] = v[14]
	dst[30] = v[15]
	v[24] += v[28]
	v[28] += v[26]
	v[26] += v[30]
	v[30] += v[25]
	v[25] += v[29]
	v[29] += v[27]
	v[27] += v[31]
	dst[1] = v[16] + v[24]
	dst[17] = v[17] + v[25]
	dst[9] = v[18] + v[26]
	dst[25] = v[19] + v[27]
	dst[5] = v[20] + v[28]
	dst[21] = v[21] + v[29]
	dst[13] = v[22] + v[30]
	dst[29] = v[23] + v[31]
	dst[3] = v[24] + v[20]
	dst[19] = v[25] + v[21]
	dst[11] = v[26] + v[22]
	dst[27] = v[27] + v[23]
	dst[7] = v[28] + v[18]
	dst[23] = v[29] + v[19]
	dst[15] = v[30] + v[17]
	dst[31] = v[31]
}
