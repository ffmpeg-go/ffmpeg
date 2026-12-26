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

// Ported to Go from libavcodec/aptxdec.c and libavcodec/aptx.h in FFmpeg 9.1.

package aptx

const taps = 16 // The number of coefficients of a filter.

// The coefficients of the filters that make two bands from one. The second filter of a pair has the same coefficients in the
// opposite direction.
var (
	outer = pair{
		{730, -413, -9611, 43626, -121026, 269973, -585547, 2801966, 697128, -160481, 27611, 8478, -10043, 3511, 688, -897},
		{-897, 688, 3511, -10043, 8478, 27611, -160481, 697128, 2801966, -585547, 269973, -121026, 43626, -9611, -413, 730},
	}
	inner = pair{
		{1033, -584, -13592, 61697, -171156, 381799, -828088, 3962579, 985888, -226954, 39048, 11990, -14203, 4966, 973, -1268},
		{-1268, 973, 4966, -14203, 11990, 39048, -226954, 985888, 3962579, -828088, 381799, -171156, 61697, -13592, -584, 1033},
	}
)

// pair contains the coefficients of two filters.
type pair [2][taps]int32

// signal contains two copies of the last inputs of a filter.
type signal struct {
	memory   [2 * taps]int32
	position int
}

// add adds an input to the memory and returns the output of the filter.
//
// Parameters:
//   - v: the input.
//   - coefficients: the coefficients.
//   - shift: the number of bits after the binary point of the coefficients.
func (s *signal) add(v int32, coefficients *[taps]int32, shift uint) int32 {
	s.memory[s.position], s.memory[s.position+taps] = v, v
	s.position = (s.position + 1) % taps
	past, sum := (*[taps]int32)(s.memory[s.position:]), int64(0)
	for i := 0; i < taps; i += 4 {
		sum += int64(past[i])*int64(coefficients[i]) + int64(past[i+1])*int64(coefficients[i+1]) +
			int64(past[i+2])*int64(coefficients[i+2]) + int64(past[i+3])*int64(coefficients[i+3])
	}
	return clip24(round(sum, shift))
}

// joiner makes a signal from two bands. The signal has two times the sample rate.
type joiner [2]signal

// join returns two samples.
//
// Parameters:
//   - low, high: a sample of each band.
//   - filters: the coefficients.
//   - shift: refer to signal.add.
func (j *joiner) join(low, high int32, filters *pair, shift uint) (first, second int32) {
	return j[0].add(low-high, &filters[0], shift), j[1].add(low+high, &filters[1], shift)
}

// synthesis makes a signal from four bands.
type synthesis struct {
	inner [2]joiner
	outer joiner
}

// run calculates four samples.
//
// Parameters:
//   - out: the samples, with 24 bits in the high part.
//   - bands: the bands, with a sample in each.
func (s *synthesis) run(out *[bandCount]int32, bands *[bandCount]band) {
	low0, low1 := s.inner[0].join(bands[0].sample, bands[1].sample, &inner, 22)
	high0, high1 := s.inner[1].join(bands[2].sample, bands[3].sample, &inner, 22)
	out[0], out[1] = s.outer.join(low0, high0, &outer, 21)
	out[2], out[3] = s.outer.join(low1, high1, &outer, 21)
	for i := range out {
		out[i] <<= 8
	}
}
