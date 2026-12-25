// Copyright (c) 2012 Mans Rullgard <mans@mansr.com>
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

// Ported to Go from libavcodec/flacdsp.c and libavcodec/flacdsp_template.c in FFmpeg 9.1.

package flac

// predict16 adds the prediction to the residual. The sums must have a maximum of 32 bits.
//
// Parameters:
//   - samples: the first samples, which are complete, and then the residual.
//   - coefficients: the filter. The first coefficient is for the oldest sample.
//   - shift: the number of bits to remove from the sums.
func predict16(samples, coefficients []int32, shift int) {
	order := len(coefficients)
	// Two samples at a time use each value of the memory two times.
	i := order
	for ; i+1 < len(samples); i += 2 {
		past := samples[i-order:][:order+2]
		c, d := coefficients[0], past[0]
		var first, second int32
		for j := 1; j < len(coefficients); j++ {
			first += c * d
			d = past[j]
			second += c * d
			c = coefficients[j]
		}
		first += c * d
		d = past[order] + first>>shift
		past[order] = d
		second += c * d
		past[order+1] += second >> shift
	}
	if i < len(samples) {
		sum := int32(0)
		for j, c := range coefficients {
			sum += c * samples[i-order+j]
		}
		samples[i] += sum >> shift
	}
}

// predict32 is the same as [predict16] for sums with a maximum of 64 bits. T is the type of the samples.
//
// Parameters:
//   - samples: the first samples are complete. The function calculates the others.
//   - residual: the residual. It can be the same slice as samples.
//   - coefficients, shift: refer to predict16.
func predict32[T int32 | int64](samples []T, residual, coefficients []int32, shift int) {
	order := len(coefficients)
	for i := order; i < len(samples); i++ {
		past := samples[i-order:][:order]
		sum := int64(0)
		for j, c := range coefficients {
			sum += int64(c) * int64(past[j])
		}
		samples[i] = T(int64(residual[i]) + sum>>shift)
	}
}

// interleave writes the samples of a frame to a packed buffer.
//
// Parameters:
//   - dst: the buffer.
//   - src: the samples of each channel.
//   - mode: the relation between the channels.
//   - shift: the number of bits to add to each sample.
func interleave[T int16 | int32](dst []T, src [][]int32, mode stereoMode, shift int) {
	if len(src) != 2 {
		for c, samples := range src {
			at := c
			for _, v := range samples {
				dst[at] = T(v << shift)
				at += len(src)
			}
		}
		return
	}
	first, second := src[0], src[1][:len(src[0])]
	dst = dst[:2*len(first)]
	switch mode {
	case independent:
		for i, a := range first {
			dst[2*i], dst[2*i+1] = T(a<<shift), T(second[i]<<shift)
		}
	case leftSide:
		for i, a := range first {
			dst[2*i], dst[2*i+1] = T(a<<shift), T((a-second[i])<<shift)
		}
	case rightSide:
		for i, a := range first {
			dst[2*i], dst[2*i+1] = T((a+second[i])<<shift), T(second[i]<<shift)
		}
	case midSide:
		for i, a := range first {
			b := second[i]
			a -= b >> 1
			dst[2*i], dst[2*i+1] = T((a+b)<<shift), T(a<<shift)
		}
	}
}

// addSide replaces a difference of 33 bits by the samples of its channel.
//
// Parameters:
//   - channels: the samples. The function changes the channel that the difference replaces.
//   - side: the difference.
//   - mode: the relation between the channels.
func addSide(channels [][]int32, side []int64, mode stereoMode) {
	first, second := channels[0], channels[1]
	for i, d := range side {
		switch mode {
		case leftSide:
			second[i] = int32(int64(first[i]) - d)
		case rightSide:
			first[i] = int32(int64(second[i]) + d)
		case midSide:
			a := int64(first[i]) - d>>1
			first[i], second[i] = int32(a+d), int32(a)
		}
	}
}
