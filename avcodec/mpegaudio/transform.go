// MPEG Audio synthesis window and inverse modified discrete cosine transform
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

// Ported to Go from libavcodec/mpegaudiodsp.c, libavcodec/mpegaudiodsp_template.c and libavcodec/mpegaudiodec_template.c in FFmpeg 9.1.

package mpegaudio

import (
	"math"
	"unsafe"

	"github.com/avsuite-go/ffmpeg/internal/kernel"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

// windowBits is the number of bits after the point in the window for fixed-point numbers.
const windowBits = 16

// transformScale is a factor that keeps the results of the inverse transform small. The tables for the scale factors contain
// the opposite factor.
const transformScale = 1.759

// fullWindow returns both halves of the window of the synthesis filter.
//
// Parameters:
//   - convert: a function that changes the type of a value.
func fullWindow[T number](convert func(int32) T) (w [512]T) {
	for i, v := range synthesisWindow {
		x := convert(v)
		w[i] = x
		if i&63 != 0 {
			x = -x
		}
		if i != 0 {
			w[512-i] = x
		}
	}
	return w
}

var (
	fixedSynthesis = fullWindow(func(v int32) int32 { return v })
	floatSynthesis = fullWindow(func(v int32) float32 { return float32(float64(v) / (1 << (16 + fractionBits))) })
)

// floatWindowPlain is the plain version of [floatWindow].
//
// Parameters: refer to floatWindow.
func floatWindowPlain(dst *[bands]float32, buffer *[bands + 512]float32) {
	w := &floatSynthesis
	var sum float32
	for i := 0; i < 512; i += 64 {
		sum += float32(w[i] * buffer[16+i])
	}
	for i := 0; i < 512; i += 64 {
		sum -= float32(w[32+i] * buffer[48+i])
	}
	dst[0] = sum
	// Two samples use the same numbers of the buffer.
	for j := 1; j < 16; j++ {
		var first, second float32
		for i := 0; i < 512; i += 64 {
			v := buffer[16+j+i]
			first += float32(w[j+i] * v)
			second -= float32(w[32-j+i] * v)
		}
		for i := 0; i < 512; i += 64 {
			v := buffer[48-j+i]
			first -= float32(w[32+j+i] * v)
			second -= float32(w[64-j+i] * v)
		}
		dst[j], dst[32-j] = first, second
	}
	dst[16] = middleSample(buffer)
}

// middleSample returns the sample 16 of a block, which uses only one half of the numbers that the other samples use.
//
// Parameters:
//   - buffer: the memory of the synthesis filter.
func middleSample(buffer *[bands + 512]float32) (sum float32) {
	for i := 0; i < 512; i += 64 {
		sum -= float32(floatSynthesis[48+i] * buffer[32+i])
	}
	return sum
}

// rounding is the state of [fixedWindow].
type rounding struct {
	error         int64     // The part of the last sample that was too small for the output.
	first, second [16]int64 // Memory for fixedSums. Without it, each call of a kernel allocates new memory.
}

// fixedWindow makes 32 samples from the memory of the synthesis filter. The error of each sample goes to the next one.
//
// Parameters:
//   - dst: the samples.
//   - buffer: the memory, which starts at the last block.
//   - r: the error of the last sample. The function changes it.
func fixedWindow(dst *[bands]int16, buffer *[bands + 512]int32, r *rounding) {
	const shift = windowBits + fractionBits - 15
	fixedSums.Best(&r.first, &r.second, buffer)
	sum := r.error
	// output adds a number to the sum and removes one sample from it.
	output := func(i int, v int64) {
		sum += v
		dst[i] = int16(min(max(int32(sum>>shift), math.MinInt16), math.MaxInt16))
		sum &= 1<<shift - 1
	}
	output(0, r.first[0])
	for j := 1; j < 16; j++ {
		output(j, r.first[j])
		output(32-j, r.second[j])
	}
	middle := int64(0)
	for i := 0; i < 512; i += 64 {
		middle -= int64(fixedSynthesis[48+i]) * int64(buffer[32+i])
	}
	output(16, middle)
	r.error = sum
}

// fixedSums calculates the samples of a block before the function removes the bits after the point. Sample 16 is not there.
//
// Parameters:
//   - first: the samples from 0 to 15.
//   - second: the samples 32-j for each index j. The number 0 has no meaning.
//   - buffer: the memory, which starts at the last block.
var fixedSums = kernel.New(fixedSumsPlain)

// fixedSumsPlain is the plain version of [fixedSums].
//
// Parameters: refer to fixedSums.
func fixedSumsPlain(first, second *[16]int64, buffer *[bands + 512]int32) {
	w := &fixedSynthesis
	first[0] = 0
	for i := 0; i < 512; i += 64 {
		first[0] += int64(w[i])*int64(buffer[16+i]) - int64(w[32+i])*int64(buffer[48+i])
	}
	// Two samples use the same numbers of the buffer.
	for j := 1; j < 16; j++ {
		var x, y int64
		for i := 0; i < 512; i += 64 {
			a, b := int64(buffer[16+j+i]), int64(buffer[48-j+i])
			x += int64(w[j+i])*a - int64(w[32+j+i])*b
			y -= int64(w[32-j+i])*a + int64(w[64-j+i])*b
		}
		first[j], second[j] = x, y
	}
}

// These are the windows of the inverse transform. Refer to [functions].
var floatWindows, fixedWindows = transformWindows()

// transformWindows calculates the windows of the inverse transform.
func transformWindows() (floats [8][36]float32, fixed [8][36]int32) {
	sine := func(angle float64) float64 { return libm.Sin(math.Pi * angle) }
	for i := range 36 {
		x := float64(i) + 0.5
		long := sine(x / 36)
		start, stop := long, long // The blocks before and after short blocks.
		switch {
		case i < 6:
			stop = 0
		case i < 12:
			stop = libm.Sin(math.Pi * (float64(i-6) + 0.5) / 12)
		case i < 18:
			stop = 1
		case i < 24:
			start = 1
		case i < 30:
			start = libm.Sin(math.Pi * (float64(i-18) + 0.5) / 12)
		default:
			start = 0
		}
		long = libm.Sin(math.Pi * x / 36)
		if i >= 18 {
			stop = long
		} else {
			start = long
		}
		// The last step of the inverse transform is a part of the window.
		last := 0.5 * transformScale / libm.Cos(math.Pi*float64(2*i+19)/72)
		for kind, v := range [4]float64{long, start, long, stop} {
			position := i
			if kind == 2 {
				if i%3 != 1 {
					continue
				}
				position = i / 3
			}
			v = v * last / 32
			floats[kind][position], fixed[kind][position] = float32(v), int32(float64(v*(1<<32))+0.5)
			// The odd bands have the opposite order of frequencies. The sign of each second number corrects this.
			sign := 1 - 2*(position&1)
			floats[kind+4][position] = float32(sign) * floats[kind][position]
			fixed[kind+4][position] = int32(sign) * fixed[kind][position]
		}
	}
	return floats, fixed
}

// transformLong does the inverse transform for a long block and adds the memory of the block before it. It is a fast
// algorithm that B. G. Lee described, with a transform of 9 numbers in each half.
//
// Parameters:
//   - dst: the results. Each second index is 32 larger, because dst has the samples of all bands.
//   - memory: the memory for the next block.
//   - in: the frequencies. The function changes them.
//   - w: the window.
func transformLong[T number](dst []T, memory, in *[18]T, w *[36]T) {
	var (
		c1 = factor[T](0.98480775301220805936 / 2)
		c2 = factor[T](0.93969262078590838405 / 2)
		c3 = factor[T](0.86602540378443864676 / 2)
		c4 = factor[T](0.76604444311897803520 / 2)
		c5 = factor[T](0.64278760968653932632 / 2)
		c7 = factor[T](0.34202014332566873304 / 2)
		c8 = factor[T](0.17364817766693034885 / 2)
	)
	for i := 17; i >= 1; i-- {
		in[i] += in[i-1]
	}
	for i := 17; i >= 3; i -= 2 {
		in[i] += in[i-2]
	}
	var tmp [18]T
	for j := range 2 {
		x0, x1, x2, x3, x4 := in[j], in[2+j], in[4+j], in[6+j], in[8+j]
		x5, x6, x7, x8 := in[10+j], in[12+j], in[14+j], in[16+j]
		t2 := x4 + x8 - x2
		t3 := x0 + half(x6)
		t1 := x0 - x6
		tmp[6+j] = t1 - half(t2)
		tmp[16+j] = t1 + t2

		t0 := scale(x2+x4, c2, 2)
		t1 = scale(x4-x8, -2*c8, 1)
		t2 = scale(x2+x8, -c4, 2)
		tmp[10+j] = t3 - t0 - t2
		tmp[2+j] = t3 + t0 + t1
		tmp[14+j] = t3 + t2 - t1

		tmp[4+j] = scale(x5+x7-x1, -c3, 2)
		t2 = scale(x1+x5, c1, 2)
		t3 = scale(x5-x7, -2*c7, 1)
		t0 = scale(x3, c3, 2)
		t1 = scale(x1+x7, -c5, 2)
		tmp[j] = t2 + t3 + t0
		tmp[12+j] = t2 + t1 - t0
		tmp[8+j] = t3 - t1 - t0
	}

	// These are 0.5/cos((2*i+1)*pi/36).
	short := [5]T{
		factor[T](0.50190991877167369479 / 2), factor[T](0.51763809020504152469 / 2), factor[T](0.55168895948124587824 / 2),
		factor[T](0.61038729438072803416 / 2), factor[T](0.70710678118654752439 / 2),
	}
	long := [4]T{
		longFactor[T](5.73685662283492756461), longFactor[T](1.93185165257813657349), longFactor[T](1.18310079157624925896),
		longFactor[T](0.87172339781054900991),
	}
	// output writes two results, and two numbers for the next block.
	output := func(i int, now, next T) {
		_ = dst[17*bands]
		k := 17 - i
		dst[i*bands] = scale(now, w[i], 1) + memory[i]
		dst[k*bands] = scale(now, w[k], 1) + memory[k]
		memory[i], memory[k] = scale(next, w[18+i], 1), scale(next, w[18+k], 1)
	}
	for j := range 4 {
		t0, t1, t2, t3 := tmp[4*j], tmp[4*j+2], tmp[4*j+1], tmp[4*j+3]
		s0, s2 := t1+t0, t1-t0
		s1, s3 := scale(t3+t2, short[j], 2), scaleLong(t3-t2, long[j])
		output(8-j, s0-s1, s0+s1)
		output(j, s2-s3, s2+s3)
	}
	s0, s1 := tmp[16], scale(tmp[17], short[4], 2)
	output(4, s0-s1, s0+s1)
}

// transformShort does the inverse transform for one of the three parts of a short block.
//
// Parameters:
//   - in: the frequencies. The function uses each third one.
func transformShort[T number](in []T) (out [12]T) {
	var (
		c3 = factor[T](0.86602540378443864676 / 2)
		c4 = factor[T](0.70710678118654752439 / 2)
		c5 = factor[T](0.51763809020504152469 / 2)
		c6 = factor[T](1.93185165257813657349 / 4)
	)
	_ = in[15]
	x0, x1, x2, x3, x4, x5 := in[0], in[3]+in[0], in[6]+in[3], in[9]+in[6], in[12]+in[9], in[15]+in[12]
	x5 += x3
	x3 += x1
	x2, x3 = scale(x2, c3, 2), scale(x3, c3, 4)

	t1, t2 := x0-x4, scale(x1-x5, c4, 2)
	out[7], out[10] = t1+t2, t1+t2
	out[1], out[4] = t1-t2, t1-t2

	x0 += half(x4)
	x4 = x0 + x2
	x5 += 2 * x1
	x1 = scale(x5+x3, c5, 1)
	out[8], out[9] = x4+x1, x4+x1
	out[2], out[3] = x4-x1, x4-x1

	x0 -= x2
	x5 = scale(x5-x3, c6, 2)
	out[0], out[5] = x0-x5, x0-x5
	out[6], out[11] = x0+x5, x0+x5
	return out
}

// transformThree does the inverse transform for a short block and adds the memory of the block before it.
//
// Parameters: refer to [transformLong].
func transformThree[T number](dst []T, memory, in *[18]T, w *[36]T) {
	var sums [36]T // The three parts overlap. The first 18 numbers are the output.
	copy(sums[:], memory[:])
	for part := range 3 {
		out := transformShort(in[part:])
		for i := range 6 {
			at := 6 + 6*part + i
			sums[at] += scale(out[i], w[i], 1)
			sums[at+6] = scale(out[i+6], w[i+6], 1)
		}
	}
	for i, v := range sums[:18] {
		dst[bands*i] = v
	}
	copy(memory[:], sums[18:])
}

// asSlice returns the samples of several blocks as one slice.
//
// Parameters:
//   - blocks: the blocks.
func asSlice[T number](blocks [][bands]T) []T {
	return unsafe.Slice(&blocks[0][0], bands*len(blocks))
}
