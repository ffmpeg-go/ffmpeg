// Kaiser-Bessel Derived window and vector functions for audio
// Copyright 2005 Balatoni Denes
// Copyright 2006 Loren Merritt
// Copyright (c) 2012
//      MIPS Technologies, Inc., California.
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

// Ported to Go from libavcodec/kbdwin.c, libavcodec/wma_freqs.c, libavutil/float_dsp.c and libavutil/fixed_dsp.c in FFmpeg 9.1.

// Package audiodsp contains the windows and the functions for groups of samples that several audio codecs use.
package audiodsp

import (
	"math"

	"github.com/avsuite-go/ffmpeg/internal/kernel"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

// The products in this file have an explicit conversion. It prevents a fused operation, which gives a different result.

// SineWindow calculates the first half of a sine window. An int32 window has 31 bits after the point.
//
// Parameters:
//   - window: the output. Its length is the half of the length of the full window.
func SineWindow[T float32 | int32](window []T) {
	step := math.Pi / (2 * float64(len(window)))
	for i := range window {
		v := libm.Sin32(float32((float64(i) + 0.5) * step))
		if T(1)/2 == 0 {
			window[i] = T(int32(math.Floor(float64(float64(v)*(1<<31)) + 0.5)))
		} else {
			window[i] = T(v)
		}
	}
}

// KBDWindow calculates the first half of a Kaiser-Bessel derived window. An int32 window has 31 bits after the point.
//
// Parameters:
//   - window: the output. Its length is the half of the length of the full window, and it is even.
//   - alpha: the shape of the window.
func KBDWindow[T float32 | int32](window []T, alpha float64) {
	n := len(window)
	step := alpha * math.Pi / float64(n)
	factor := 4 * step * step
	kaiser := make([]float64, n/2+1) // The other half of this function is symmetrical.
	scale := 0.0
	for i := range kaiser {
		kaiser[i] = libm.BesselI0(math.Sqrt(float64(i*(n-i)) * factor))
		if i > 0 && i < n/2 {
			scale += float64(2 * kaiser[i])
		} else {
			scale += kaiser[i]
		}
	}
	scale = 1 / (scale + 1)
	sum := 0.0
	for i := range window {
		sum += kaiser[min(i, n-i)]
		v := math.Sqrt(float64(sum * scale))
		if T(1)/2 == 0 {
			v = math.RoundToEven(float64(math.MaxInt32 * v))
		}
		window[i] = T(v)
	}
}

// These are the hot functions. The slices of one call have the lengths that the comments give.
var (
	// Overlap joins the end of one block with the start of the next block. The parameters are:
	//   - dst: 2*n samples.
	//   - last: the n samples from the last block.
	//   - next: the n samples of the present block.
	//   - window: the first half of the window, with 2*n numbers.
	Overlap = kernel.New(overlap)

	// Window multiplies two blocks by the two halves of a symmetrical window. The parameters are:
	//   - dst: 2*n samples.
	//   - first, second: the blocks, with n samples each.
	//   - window: the first half of the window, with n numbers.
	Window = kernel.New(applyWindow)

	// Scale multiplies the samples in src by a factor and writes them to dst. The slices have the same length.
	Scale = kernel.New(scale)

	// MulAdd multiplies the samples in src by a factor and adds them to dst. The slices have the same length.
	MulAdd = kernel.New(mulAdd[float32])

	// MulAddFused and MulAddFused64 do the same as MulAdd. But the versions with vectors round only one time, as in the
	// assembly code for some filters of FFmpeg.
	MulAddFused   = kernel.New(mulAdd[float32])
	MulAddFused64 = kernel.New(mulAdd[float64])

	// Multiply multiplies the samples in dst by the samples in src. The slices have the same length.
	Multiply = kernel.New(multiply)

	// Butterfly replaces two blocks with their sum and their difference. The slices have the same length.
	Butterfly = kernel.New(butterfly)
)

// overlap is the plain version of [Overlap].
func overlap(dst, last, next, window []float32) { overlapFrom(0, dst, last, next, window) }

// overlapFrom does a part of [Overlap].
//
// Parameters:
//   - first: the first sample of the last block to use. The function also ignores the same number of samples at the end of
//     the present block.
//   - dst, last, next, window: refer to Overlap.
func overlapFrom(first int, dst, last, next, window []float32) {
	n := len(dst) / 2
	low, high := dst[:n], dst[n:2*n]
	last, next, rising, falling := last[:n], next[:n], window[:n], window[n:2*n]
	for i := first; i < len(low); i++ {
		j := n - 1 - i
		s0, s1, w0, w1 := last[i], next[j], rising[i], falling[j]
		low[i] = float32(s0*w1) - float32(s1*w0)
		high[j] = float32(s0*w0) + float32(s1*w1)
	}
}

// OverlapInt32 is [Overlap] for integers. The window has 31 bits after the point.
//
// Parameters: refer to Overlap.
func OverlapInt32(dst, last, next, window []int32) {
	n := len(dst) / 2
	low, high := dst[:n], dst[n:2*n]
	last, next, rising, falling := last[:n], next[:n], window[:n], window[n:2*n]
	for i := range low {
		j := n - 1 - i
		s0, s1, w0, w1 := int64(last[i]), int64(next[j]), int64(rising[i]), int64(falling[j])
		low[i] = int32((s0*w1 - s1*w0 + 1<<30) >> 31)
		high[j] = int32((s0*w0 + s1*w1 + 1<<30) >> 31)
	}
}

// OverlapInt16 is [Overlap] for integers. It limits the samples.
//
// Parameters:
//   - dst, last, next, window: refer to Overlap.
//   - bits: the number of bits to remove.
func OverlapInt16(dst []int16, last, next, window []int32, bits uint) {
	n := len(dst) / 2
	low, high := dst[:n], dst[n:2*n]
	last, next, rising, falling := last[:n], next[:n], window[:n], window[n:2*n]
	round := int64(1) << bits >> 1
	for i := range low {
		j := n - 1 - i
		s0, s1, w0, w1 := int64(last[i]), int64(next[j]), int64(rising[i]), int64(falling[j])
		a := ((s0*w1-s1*w0+1<<30)>>31 + round) >> bits
		b := ((s0*w0+s1*w1+1<<30)>>31 + round) >> bits
		low[i] = int16(min(max(a, math.MinInt16), math.MaxInt16))
		high[j] = int16(min(max(b, math.MinInt16), math.MaxInt16))
	}
}

// applyWindow is the plain version of [Window].
func applyWindow(dst, first, second, window []float32) {
	applyWindowFrom(0, dst, first, second, window)
}

// applyWindowFrom does a part of [Window].
//
// Parameters:
//   - start: the first sample of each block to use.
//   - dst, first, second, window: refer to Window.
func applyWindowFrom(start int, dst, first, second, window []float32) {
	n := len(window)
	rising, falling := dst[:n], dst[n:2*n]
	first, second = first[:n], second[:n]
	for i := start; i < n; i++ {
		rising[i] = first[i] * window[i]
		falling[i] = second[i] * window[n-1-i]
	}
}

// WindowInt32 is [Window] for integers. The window has 31 bits after the point.
//
// Parameters: refer to Window.
func WindowInt32(dst, first, second, window []int32) {
	n := len(window)
	rising, falling := dst[:n], dst[n:2*n]
	first, second = first[:n], second[:n]
	for i, w := range window {
		j := n - 1 - i
		rising[i] = int32((int64(first[i])*int64(w) + 1<<30) >> 31)
		falling[j] = int32((int64(second[j])*int64(w) + 1<<30) >> 31)
	}
}

// scale is the plain version of [Scale].
func scale(dst, src []float32, factor float32) {
	dst = dst[:len(src)]
	for i, v := range src {
		dst[i] = v * factor
	}
}

// mulAdd is the plain version of [MulAdd].
func mulAdd[T float32 | float64](dst, src []T, factor T) {
	dst = dst[:len(src)]
	for i, v := range src {
		dst[i] += T(v * factor)
	}
}

// multiply is the plain version of [Multiply].
func multiply(dst, src []float32) {
	dst = dst[:len(src)]
	for i, v := range src {
		dst[i] *= v
	}
}

// butterfly is the plain version of [Butterfly].
func butterfly(a, b []float32) {
	b = b[:len(a)]
	for i, v := range a {
		a[i], b[i] = v+b[i], v-b[i]
	}
}

// CriticalFrequencies has the highest frequency of each critical band of the human hearing, in Hz.
var CriticalFrequencies = [25]int{
	100, 200, 300, 400, 510, 630, 770, 920, 1080, 1270, 1480, 1720, 2000, 2320, 2700, 3150, 3700, 4400, 5300, 6400, 7700,
	9500, 12000, 15500, 24500,
}
