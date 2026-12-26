// Copyright (c) 2000, 2001 Fabrice Bellard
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

// Ported to Go from libavcodec/mpegaudioenc.c and libavcodec/mpegaudiotab.h in FFmpeg 9.1.

package mpegaudio

import (
	"math/bits"

	"github.com/avsuite-go/ffmpeg/internal/kernel"
)

const (
	encoderBits  = 15 // The number of bits after the point in the transform of the encoder.
	analysisBits = 14 // The number of bits after the point in the window of the encoder.
	historySize  = 4096
)

// analysisWindow is the window of the filter that divides the audio into bands.
var analysisWindow = func() (w [512]int16) {
	const remove = windowBits - analysisBits
	for i, v := range fullWindow(func(v int32) int32 { return (v + 1<<(remove-1)) >> remove }) {
		w[i] = int16(v)
	}
	return w
}()

// analysisFilter divides the samples of one channel into bands.
type analysisFilter struct {
	history [historySize]int16 // The last samples, in the opposite order.
	next    int                // The position of the next block in the history.
	sums    [64]int32          // Memory for analysisSums. Without it, each call of a kernel allocates new memory.
}

// analysisSums multiplies a block with the window and adds the products at the distance 64.
//
// Parameters:
//   - sums: the results.
//   - block: the samples.
var analysisSums = kernel.New(analysisSumsPlain)

// analysisSumsPlain is the plain version of [analysisSums].
//
// Parameters: refer to analysisSums.
func analysisSumsPlain(sums *[64]int32, block *[512]int16) {
	for i := range sums {
		sum := int32(0)
		for j := i; j < 512; j += 64 {
			sum += int32(block[j]) * int32(analysisWindow[j])
		}
		sums[i] = sum
	}
}

// split makes one sample for each band.
//
// Parameters:
//   - dst: the samples of the bands.
//   - samples: at least 32 samples of the channel.
//   - step: the distance between two samples of the channel.
func (f *analysisFilter) split(dst *[bands]int32, samples []int16, step int) {
	block := (*[512]int16)(f.history[f.next:])
	for i := range bands {
		block[bands-1-i] = samples[i*step]
	}
	sums := &f.sums
	analysisSums.Best(sums, block)
	const shift = analysisBits + 15 - encoderBits
	var t [bands]int32
	t[0] = sums[16] >> shift
	for i := 1; i <= 16; i++ {
		t[i] = (sums[16+i] + sums[16-i]) >> shift
	}
	for i := 17; i < 32; i++ {
		t[i] = (sums[16+i] - sums[80-i]) >> shift
	}
	analysisTransform(dst, &t)

	if f.next -= bands; f.next < 0 {
		copy(f.history[historySize-(512-bands):], f.history[:512-bands])
		f.next = historySize - 512
	}
}

// encoderFactor converts a constant to the numbers of the transform.
//
// Parameters:
//   - v: the constant.
func encoderFactor(v float64) int32 { return int32(v * (1 << encoderBits)) }

// These are the factors of the transform: 0.5/cos(x) for the angles of each step.
var (
	halfRoot  = encoderFactor(0.70710678118654752440)
	cosines8  = [2]int32{encoderFactor(0.54119610014619701222), encoderFactor(1.3065629648763763537)}
	cosines16 = [4]int32{
		encoderFactor(0.50979557910415917998), encoderFactor(2.5629154477415054814),
		encoderFactor(0.89997622313641556513), encoderFactor(0.60134488693504528634),
	}
	cosines32 = [8]int32{
		encoderFactor(0.5024192861881556782), encoderFactor(5.1011486186891552563),
		encoderFactor(0.78815462345125020249), encoderFactor(0.64682178335999007679),
		encoderFactor(0.56694403481635768927), encoderFactor(1.0606776859903470633),
		encoderFactor(1.7224470982383341955), encoderFactor(0.52249861493968885462),
	}
	cosines64 = [16]int32{
		encoderFactor(10.19000812354803287), encoderFactor(0.674808341455005678),
		encoderFactor(1.1694399334328846596), encoderFactor(0.53104259108978413284),
		encoderFactor(2.0577810099534108446), encoderFactor(0.58293496820613388554),
		encoderFactor(0.83934964541552681272), encoderFactor(0.50547095989754364798),
		encoderFactor(3.4076084184687189804), encoderFactor(0.62250412303566482475),
		encoderFactor(0.97256823786196078263), encoderFactor(0.51544730992262455249),
		encoderFactor(1.4841646163141661852), encoderFactor(0.5531038960344445421),
		encoderFactor(0.74453627100229857749), encoderFactor(0.5006029982351962726),
	}
)

// analysisTransform is an inverse cosine transform of 32 numbers. It does not use the factor 1/sqrt(2) for the first number.
//
// Parameters:
//   - dst: the result.
//   - t: the numbers. The function changes them.
func analysisTransform(dst, t *[bands]int32) {
	product := func(a, b int32) int32 { return int32(int64(a) * int64(b) >> encoderBits) }
	// butterfly multiplies the element b, and writes the sum with the element a to a, and the difference to b.
	butterfly := func(a, b int, factor int32) {
		x, y := t[a], product(t[b], factor)
		t[a], t[b] = x+y, x-y
	}
	for i := 31; i >= 3; i -= 2 {
		t[i] += t[i-2]
	}
	for i := 30; i > 2; i -= 4 {
		t[i] += t[i-4]
		t[i+1] += t[i-3]
	}
	for i := 28; i > 4; i -= 8 {
		for j := i; j < i+4; j++ {
			t[j] += t[j-8]
		}
	}
	for i := 0; i < 32; i += 16 {
		for _, j := range [...]int{3, 6, 11, 12, 13, 15} {
			t[i+j] = -t[i+j]
		}
	}
	for i := range 8 {
		x := product(t[16+i], halfRoot)
		sum, minus := t[i]+x, t[i]-x
		y := product(-(t[24+i] + t[8+i]), halfRoot)
		first, second := product(t[8+i]-y, cosines8[0]), product(t[8+i]+y, cosines8[1])
		t[i], t[24+i] = sum+first, sum-first
		t[8+i], t[16+i] = minus-second, minus+second
	}
	for i := range 4 {
		butterfly(i, 28+i, cosines16[0])
		butterfly(24+i, 4+i, cosines16[1])
		butterfly(8+i, 20+i, cosines16[2])
		butterfly(16+i, 12+i, cosines16[3])
	}
	for i := range 4 {
		first, second := cosines32[2*i], cosines32[2*i+1]
		for j := range 2 {
			butterfly(4*i+j, 30-4*i+j, first)
			butterfly(28-4*i+j, 2+4*i+j, second)
		}
	}
	for i, factor := range cosines64 {
		butterfly(30-2*i, 1+2*i, factor)
	}
	for i := range dst {
		dst[i] = t[bits.Reverse8(uint8(i))>>3]
	}
}
