// audio conversion
// Copyright (c) 2006 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libswresample/audioconvert.c in FFmpeg 9.1.

package swresample

import (
	"math"
	"unsafe"

	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/kernel"
)

// conversion converts the samples of one channel, or of all channels if the steps are 1.
//
// Parameters:
//   - dst, src: the bytes from the first sample. dst has space for all samples.
//   - dstStep, srcStep: the number of samples from one sample to the next.
type conversion func(dst, src []byte, dstStep, srcStep int)

// formatPair identifies a conversion. The formats are packed.
type formatPair struct{ out, in avutil.SampleFormat }

// conversions contains the versions of all conversions.
var conversions = map[formatPair]*kernel.Table[conversion]{}

func init() {
	fromInteger[uint8](avutil.SampleU8)
	fromInteger[int16](avutil.SampleS16)
	fromInteger[int32](avutil.SampleS32)
	fromInteger[int64](avutil.SampleS64)
	fromFloat[float32](avutil.SampleFloat)
	fromFloat[float64](avutil.SampleDouble)
}

// integer lists the types of integer samples.
type integer interface{ uint8 | int16 | int32 | int64 }

// float lists the types of floating-point samples.
type float interface{ float32 | float64 }

// fromInteger adds all conversions from an integer format.
//
// Parameters:
//   - in: the format. It must agree with the type S.
func fromInteger[S integer](in avutil.SampleFormat) {
	add(avutil.SampleU8, in, integerToInteger[uint8, S])
	add(avutil.SampleS16, in, integerToInteger[int16, S])
	add(avutil.SampleS32, in, integerToInteger[int32, S])
	add(avutil.SampleS64, in, integerToInteger[int64, S])
	add(avutil.SampleFloat, in, integerToFloat[float32, S])
	add(avutil.SampleDouble, in, integerToFloat[float64, S])
}

// fromFloat adds all conversions from a floating-point format.
//
// Parameters:
//   - in: the format. It must agree with the type S.
func fromFloat[S float](in avutil.SampleFormat) {
	add(avutil.SampleU8, in, floatToInteger[uint8, S])
	add(avutil.SampleS16, in, floatToInteger[int16, S])
	add(avutil.SampleS32, in, floatToInteger[int32, S])
	add(avutil.SampleS64, in, floatToInt64[S])
	add(avutil.SampleFloat, in, floatToFloat[float32, S])
	add(avutil.SampleDouble, in, floatToFloat[float64, S])
}

// add makes the table for one conversion.
//
// Parameters:
//   - out, in: the formats.
//   - plain: the plain Go version.
func add(out, in avutil.SampleFormat, plain conversion) {
	conversions[formatPair{out, in}] = kernel.New(plain)
}

// integerRange describes an integer type.
//
// It returns the number of bits in a sample and the value for silence.
func integerRange[T integer]() (bits, silence int) {
	bits = int(unsafe.Sizeof(T(0))) * 8
	if bits == 8 {
		silence = 128
	}
	return bits, silence
}

// integerToInteger keeps the most important bits of each sample.
//
// Parameters: refer to [conversion].
func integerToInteger[D, S integer](dst, src []byte, dstStep, srcStep int) {
	out, in := avutil.View[D](dst), avutil.View[S](src)
	outBits, outSilence := integerRange[D]()
	inBits, inSilence := integerRange[S]()
	// Move each sample to the top of 64 bits, and then down.
	up, down := (64-inBits)&63, (64-outBits)&63
	for i, o := 0, 0; i < len(in) && o < len(out); i, o = i+srcStep, o+dstStep {
		out[o] = D((int64(in[i])-int64(inSilence))<<up>>down + int64(outSilence))
	}
}

// integerToFloat gives the samples the range from -1 to 1.
//
// Parameters: refer to [conversion].
func integerToFloat[D float, S integer](dst, src []byte, dstStep, srcStep int) {
	out, in := avutil.View[D](dst), avutil.View[S](src)
	bits, silence := integerRange[S]()
	scale := D(math.Ldexp(1, 1-bits))
	for i, o := 0, 0; i < len(in) && o < len(out); i, o = i+srcStep, o+dstStep {
		out[o] = D(int64(in[i])-int64(silence)) * scale
	}
}

// floatToInteger rounds each sample to the nearest integer, or to the even integer if two are equally near.
// Samples outside the range get the nearest limit. A sample that is not a number gets the lowest value.
//
// The assembly code of FFmpeg gives the lowest value for samples that are much too large, but its C code
// does not. The port obeys the C code.
//
// Parameters: refer to [conversion].
func floatToInteger[D uint8 | int16 | int32, S float](dst, src []byte, dstStep, srcStep int) {
	out, in := avutil.View[D](dst), avutil.View[S](src)
	bits, silence := integerRange[D]()
	scale := math.Ldexp(1, bits-1)
	low, high := -scale, scale-1
	for i, o := 0, 0; i < len(in) && o < len(out); i, o = i+srcStep, o+dstStep {
		v := math.RoundToEven(float64(in[i]) * scale)
		if !(v >= low) {
			v = low
		}
		if v > high {
			v = high
		}
		out[o] = D(int(v) + silence)
	}
}

// floatToInt64 is [floatToInteger] for 64-bit samples. FFmpeg has no limits for this format. Thus samples
// outside the range, which includes 1.0, get the lowest value, as in FFmpeg on x86 machines.
//
// Parameters: refer to [conversion].
func floatToInt64[S float](dst, src []byte, dstStep, srcStep int) {
	const scale = 1 << 63
	out, in := avutil.View[int64](dst), avutil.View[S](src)
	for i, o := 0, 0; i < len(in) && o < len(out); i, o = i+srcStep, o+dstStep {
		if v := math.RoundToEven(float64(in[i]) * scale); v >= -scale && v < scale {
			out[o] = int64(v)
		} else {
			out[o] = math.MinInt64
		}
	}
}

// floatToFloat changes the precision.
//
// Parameters: refer to [conversion].
func floatToFloat[D, S float](dst, src []byte, dstStep, srcStep int) {
	out, in := avutil.View[D](dst), avutil.View[S](src)
	for i, o := 0, 0; i < len(in) && o < len(out); i, o = i+srcStep, o+dstStep {
		out[o] = D(in[i])
	}
}
