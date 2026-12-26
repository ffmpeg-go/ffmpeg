// Numbers of the AAC decoder
// Copyright (c) 2005-2006 Oded Shimon ( ods15 ods15 dyndns org )
// Copyright (c) 2006-2007 Maxim Gavrilov ( maxim.gavrilov gmail com )
// Copyright (c) 2008-2013 Alex Converse <alex.converse@gmail.com>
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

// Ported to Go from libavcodec/aac_defines.h, libavcodec/aactab.c, libavcodec/cbrt_tablegen.h,
// libavcodec/aac/aacdec_fixed_dequant.h and libavutil/fixed_dsp.c in FFmpeg 9.1.

package aac

import (
	"math"
	"sync"

	"github.com/avsuite-go/ffmpeg/internal/audiodsp"
)

// number is the type of the numbers in a decoder: float32, or int32 for the fixed-point decoder.
type number interface{ float32 | int32 }

// isFixed tells if T is an integer. The compiler calculates the result.
func isFixed[T number]() bool { return T(1)/2 == 0 }

// fromFloat converts a constant.
//
// Parameters:
//   - v: the constant.
//   - bits: the number of bits after the point in a fixed-point number.
func fromFloat[T number](v float32, bits int) T {
	if isFixed[T]() {
		return T(fromFloat64(float64(v), bits))
	}
	return T(v)
}

// fromFloat64 converts a constant to a fixed-point number.
//
// Parameters: refer to fromFloat.
func fromFloat64(v float64, bits int) int32 { return int32(float64(v*float64(int64(1)<<bits)) + 0.5) }

// product returns a*b.
//
// Parameters:
//   - a, b: the factors.
//   - bits: the number of bits after the point in a fixed-point factor.
func product[T number](a, b T, bits uint) T {
	if isFixed[T]() {
		return T(int32((int64(a)*int64(b) + 1<<bits>>1) >> bits))
	}
	return T(a * b)
}

// productSum returns a*b + c*d.
//
// Parameters:
//   - a, b, c, d: the factors.
//   - bits: the number of bits after the point in a fixed-point factor.
func productSum[T number](a, b, c, d T, bits uint) T {
	if isFixed[T]() {
		return T(int32((int64(a)*int64(b) + int64(c)*int64(d) + 1<<bits>>1) >> bits))
	}
	return T(a*b) + T(c*d)
}

// productDifference returns a*b - c*d.
//
// Parameters: refer to productSum.
func productDifference[T number](a, b, c, d T, bits uint) T {
	if isFixed[T]() {
		return T(int32((int64(a)*int64(b) - int64(c)*int64(d) + 1<<bits>>1) >> bits))
	}
	return T(a*b) - T(c*d)
}

// productSum4 returns a*b + c*d + e*f + g*h.
//
// Parameters: refer to productSum.
func productSum4[T number](a, b, c, d, e, f, g, h T, bits uint) T {
	if isFixed[T]() {
		return T(int32((int64(a)*int64(b) + int64(c)*int64(d) + int64(e)*int64(f) + int64(g)*int64(h) + 1<<bits>>1) >> bits))
	}
	return T(a*b) + T(c*d) + T(e*f) + T(g*h)
}

// maximum returns the larger number. If a number is NaN, the result is b, as in FFmpeg. The function max returns NaN.
//
// Parameters:
//   - a, b: the numbers.
func maximum[T number](a, b T) T {
	if a > b {
		return a
	}
	return b
}

// minimum returns the smaller number. If a number is NaN, the result is a, as in FFmpeg. The function min returns NaN.
//
// Parameters:
//   - a, b: the numbers.
func minimum[T number](a, b T) T {
	if a > b {
		return b
	}
	return a
}

// quarterPowers contains 2^(i/4).
var quarterPowers = [4]float32{1, 1.18920711500272106672, math.Sqrt2, 1.68179283050742908606}

// fixedQuarterPowers contains 2^(i/4) with 30 bits after the point.
var fixedQuarterPowers = [4]int32{1 << 30, 1276901417, 1518500250, 1805811301}

const (
	// lowestGain and highestGain are the limits of the exponent of a gain.
	lowestGain  = -100
	highestGain = 155

	// lowestExponent is the smallest exponent of a gain in USAC.
	lowestExponent = -200

	// fixedGainOffset is the difference between a gain and its exponent in the fixed-point decoder.
	fixedGainOffset = 100
)

// floatGains contains 2^(i/4) for each exponent i from lowestExponent. The noise of USAC can have larger exponents than usual.
var floatGains = func() (gains [highestGain - lowestExponent + 16]float32) {
	for i := range gains {
		exponent := i + lowestExponent
		gains[i] = float32(math.Ldexp(float64(quarterPowers[exponent&3]), exponent>>2))
	}
	return gains
}()

// gain returns the number that represents the factor 2^(exponent/4). For fixed-point numbers, it contains the exponent.
//
// Parameters:
//   - exponent: the exponent.
func gain[T number](exponent int) T {
	if isFixed[T]() {
		return T(fixedGainOffset + exponent)
	}
	return T(floatGains[exponent-lowestExponent])
}

// powerCount is the number of values that the format can contain without a sign.
const powerCount = 1 << 13

// powers contains v^(4/3) for each value v of the coefficients. The fixed-point numbers have 13 bits after the point.
var floatPowers, fixedPowers = makePowers(func(v float64) float32 { return float32(v) }),
	makePowers(func(v float64) int32 { return int32(math.RoundToEven(v * 8192)) })

// makePowers returns a function that makes the table of the powers when a decoder needs it.
//
// Parameters:
//   - convert: changes the type of a number.
func makePowers[T number](convert func(float64) T) func() *[powerCount]T {
	return sync.OnceValue(func() *[powerCount]T {
		var table [powerCount]T
		for v := range table {
			table[v] = convert(float64(v) * math.Cbrt(float64(v)))
		}
		return &table
	})
}

// scaleFixed multiplies coefficients by a gain.
//
// Parameters:
//   - dst: the output.
//   - src: the coefficients. It can be the same memory as dst.
//   - gain: the gain. If it is negative, the output has the opposite sign.
//   - offset: the number of bits to remove for a gain of zero.
func scaleFixed(dst, src []int32, gain int32, offset int) {
	sign := int32(1)
	if gain < 0 {
		sign, gain = -1, -gain
	}
	factor, shift := int64(fixedQuarterPowers[gain&3]), offset-int(gain>>2)
	dst = dst[:len(src)]
	switch {
	case shift > 31:
		clear(dst)
	case shift > 0:
		round := int32(1) << (shift - 1)
		for i, v := range src {
			dst[i] = (int32(int64(v)*factor>>32) + round) >> shift * sign
		}
	case shift > -32:
		shift += 32
		round := int64(1) << (shift - 1)
		for i, v := range src {
			dst[i] = int32((int64(v)*factor+round)>>shift) * sign
		}
	}
	// FFmpeg ignores a gain that is larger.
}

// scaleNoise changes the energy of noise and its sign.
//
// Parameters:
//   - band: the noise. The function changes it.
//   - gain: the gain. It must be zero or negative.
//   - level: the square root of the energy of the noise.
func scaleNoise(band []int32, gain, level int32) {
	exponent, bits := -gain, 0
	for ; level > math.MaxInt16; level >>= 1 {
		bits++
	}
	if level == 0 {
		clear(band)
		return
	}
	factor, shift := int64(fixedQuarterPowers[exponent&3]/level), 21+bits-int(exponent>>2)
	switch {
	case shift > 31:
		clear(band)
	case shift >= 0:
		round := int32(1) << shift >> 1
		for i, v := range band {
			band[i] = -((int32(int64(v)*factor>>32) + round) >> shift)
		}
	case shift > -32:
		shift += 32
		round := int64(1) << (shift - 1)
		for i, v := range band {
			band[i] = -int32((int64(v)*factor + round) >> shift)
		}
	default:
		for i, v := range band {
			band[i] = int32(-int64(v) * factor << -(shift + 32))
		}
	}
}

// rootFixed returns the square root of a number with 31 bits after the point.
//
// Parameters:
//   - v: the number.
func rootFixed(v int32) int32 {
	const bits = 31
	root := int32(uint32(math.Sqrt(float64(uint32(v>>1))))) << 16
	for bit := int32(1) << 15; bit != 0; bit >>= 1 {
		guess := root + bit
		if v >= int32((int64(guess)*int64(guess)+int64(bit))>>bits) {
			root = guess
		}
	}
	return root
}

// scaleBand multiplies coefficients by a gain.
//
// Parameters:
//   - dst: the output.
//   - src: the coefficients. It has the same length as dst.
//   - gain: the gain.
//   - offset: refer to scaleFixed.
func scaleBand[T number](dst, src []T, gain T, offset int) {
	switch dst := any(dst).(type) {
	case []float32:
		audiodsp.Scale.Best(dst, any(src).([]float32), float32(gain))
	case []int32:
		scaleFixed(dst, any(src).([]int32), int32(gain), offset)
	}
}

// overlap joins the end of one block with the start of the next block. Refer to [audiodsp.Overlap].
func overlap[T number](dst, last, next, window []T) {
	switch dst := any(dst).(type) {
	case []float32:
		audiodsp.Overlap.Best(dst, any(last).([]float32), any(next).([]float32), any(window).([]float32))
	case []int32:
		audiodsp.OverlapInt32(dst, any(last).([]int32), any(next).([]int32), any(window).([]int32))
	}
}

// multiply multiplies samples by a window.
//
// Parameters:
//   - dst: the samples. The function changes them.
//   - window: the window. It has the same length as dst.
func multiply[T number](dst, window []T) {
	window = window[:len(dst)]
	for i, v := range dst {
		dst[i] = product(v, window[i], 31)
	}
}

// multiplyReversed multiplies samples by a window that starts with its last number.
//
// Parameters:
//   - dst: the output.
//   - src: the samples. It has the same length as dst.
//   - window: the window. It has the same length as dst.
func multiplyReversed[T number](dst, src, window []T) {
	src = src[:len(dst)]
	for i, last := 0, len(window)-1; i < len(dst); i++ {
		dst[i] = product(src[i], window[last-i], 31)
	}
}
