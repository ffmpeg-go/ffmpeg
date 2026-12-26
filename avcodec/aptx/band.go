// Audio Processing Technology codec for Bluetooth (aptX)
//
// Copyright (C) 2017  Aurelien Jacobs <aurel@gnuage.org>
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

// Ported to Go from libavcodec/aptx.c in FFmpeg 9.1.

package aptx

import "cmp"

const maxOrder = 24 // The maximum number of coefficients of a predictor.

// quantizer contains the parameters of a frequency band.
type quantizer struct {
	levels  []int32 // The levels for each code, with one extra entry at the start.
	dithers []int32
	changes []int16
	limit   int32 // The highest value of the step code.
	order   int   // The number of coefficients of the predictor.
}

// band decodes the samples of one frequency band. It predicts each sample from the last samples and from the last differences.
type band struct {
	*quantizer
	step     int32 // The step size.
	stepCode int32 // The logarithm of the step size.

	signs       [2]int32 // The signs of the last two differences, with the oldest one first.
	weights     [2]int32 // The coefficients for the last two samples.
	factors     [maxOrder]int32
	differences [2 * maxOrder]int32 // Two copies of the last differences.
	position    int                 // The position of the oldest difference.
	sample      int32               // The last sample.
	correction  int32               // The part of the prediction that comes from the differences.
	prediction  int32
}

// newBand returns the initial state of a band.
//
// Parameters:
//   - q: the parameters.
func newBand(q *quantizer) band { return band{quantizer: q, signs: [2]int32{1, 1}} }

// round shifts a number to the right and rounds the result. If the result is between two integers, it is the even one.
//
// Parameters:
//   - v: the number.
//   - shift: the number of bits.
func round(v int64, shift uint) int64 {
	half := int64(1) << (shift - 1)
	out := (v + half) >> shift
	if v&(4*half-1) == half {
		out--
	}
	return out
}

// clip24 limits a number to 24 bits.
//
// Parameters:
//   - v: the number.
func clip24(v int64) int32 { return int32(min(max(v, -1<<23), 1<<23-1)) }

// decode decodes a sample.
//
// Parameters:
//   - code: the code of the sample.
//   - noise: the noise that the encoder added to the sample.
func (b *band) decode(code, noise int32) {
	difference := b.dequantize(code, noise)
	b.adaptWeights(int32(cmp.Compare(difference, -b.correction)))
	last := b.sample
	b.sample = clip24(int64(difference) + int64(b.prediction))
	predicted := clip24((int64(b.weights[0])*int64(last) + int64(b.weights[1])*int64(b.sample)) >> 22)
	b.correction = b.predict(difference)
	b.prediction = clip24(int64(predicted) + int64(b.correction))
}

// dequantize returns the difference for a code. It then changes the step size.
//
// Parameters:
//   - code, noise: refer to decode.
func (b *band) dequantize(code, noise int32) int32 {
	index := code ^ code>>31 + 1 // The code -1 has the same index as the code 0.
	level := b.levels[index] / 2
	if code < 0 {
		level = -level
	}
	level = clip24(round(int64(level)<<32+int64(noise)*int64(b.dithers[index]), 32))
	difference := int32(int64(b.step) * int64(level) >> 19)

	b.stepCode = min(max(int32(round(32620*int64(b.stepCode)+int64(b.changes[index])<<15, 15)), 0), b.limit)
	b.step = int32(stepSizes[b.stepCode&0xFF>>3]) << 11 >> ((b.limit - b.stepCode) >> 8)
	return difference
}

// adaptWeights changes the coefficients for the last two samples. They increase if the differences continue to have the same sign.
//
// Parameters:
//   - sign: the sign of the new difference, or zero.
func (b *band) adaptWeights(sign int32) {
	older, newer := sign*b.signs[0], sign*b.signs[1]
	b.signs = [2]int32{b.signs[1], sign | 1}

	const limit = 0x100000
	change := min(max(int32(round(int64(-newer*b.weights[1]), 1)), -limit), limit) &^ 0xF * 16
	b.weights[0] = min(max(int32(round(int64(254*b.weights[0]+0x800000*older+change), 8)), -0x300000), 0x300000)
	bound := 0x3C0000 - b.weights[0]
	b.weights[1] = min(max(int32(round(int64(255*b.weights[1]+0xC00000*newer), 8)), -bound), bound)
}

// predict adds a difference to the memory and changes the coefficients of the predictor. It returns the prediction.
//
// Parameters:
//   - difference: the new difference.
func (b *band) predict(difference int32) int32 {
	b.differences[b.position] = b.differences[b.position+b.order]
	b.position = (b.position + 1) % b.order
	b.differences[b.position+b.order] = difference

	target := int32(cmp.Compare(difference, 0)) << 23
	factors := b.factors[:b.order]
	past := b.differences[b.position:][:b.order+1] // The newest difference is the last one.
	sum, value := int64(0), past[len(factors)]
	for i := range factors {
		next := past[len(factors)-1-i]
		// The coefficient moves to the target if the older difference is not negative, and to the opposite value if it is.
		sign := next>>31 | 1
		factor := int64(factors[i])
		factor -= round(factor-int64(sign*target), 8)
		factors[i] = int32(factor)
		sum += int64(value) * factor
		value = next
	}
	return clip24(sum >> 22)
}
