// TwinVQ decoder
// Copyright (c) 2009 Vitor Sessak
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

// Ported to Go from libavcodec/twinvq.c in FFmpeg 9.1.

package twinvq

import "github.com/avsuite-go/ffmpeg/internal/libm"

// predict calculates the envelope of a spectrum from line spectral frequencies.
//
// Parameters:
//   - dst: the function writes the envelope here.
//   - pairs: the frequencies. The function changes them.
//   - k: the kind of the frame.
func (d *decoder) predict(dst, pairs []float32, k kind) {
	for i, v := range pairs {
		pairs[i] = float32(2 * libm.Cos(float64(v)))
	}
	p := predictor{pairs: pairs, cosines: d.cosines[k][:len(dst)/2]}
	switch k {
	case short:
		for i, v := range p.cosines {
			dst[i], dst[len(dst)-1-i] = p.response(v), p.response(-v)
		}
	case medium:
		p.interpolated(dst, 2)
	case long:
		p.interpolated(dst, 8)
	}
}

// predictor calculates the frequency response of a linear prediction filter.
type predictor struct {
	pairs   []float32 // The cosines of the line spectral frequencies, multiplied by 2.
	cosines []float32 // The cosines of the frequencies in the first half of the spectrum.
}

// response returns the response for one frequency.
//
// Parameters:
//   - cosine: the cosine of the frequency.
func (p *predictor) response(cosine float32) float32 {
	even, odd := float32(0.5), float32(0.5)
	cosine *= 2
	for i := 0; i+1 < len(p.pairs); i += 2 {
		even *= p.pairs[i] - cosine
		odd *= p.pairs[i+1] - cosine
	}
	odd *= float32(odd * (2 - cosine))
	even *= float32(even * (2 + cosine))
	return float32(0.5 / float64(float32(odd)+float32(even)))
}

// half is one half of a spectrum.
type half struct {
	*predictor
	dst      []float32
	isSecond bool
}

// response returns the response at a position in the half.
//
// Parameters:
//   - i: the position.
func (h *half) response(i int) float32 {
	if h.isSecond {
		return h.predictor.response(-h.cosines[len(h.dst)-1-i])
	}
	return h.predictor.response(h.cosines[i])
}

// interpolated calculates an envelope. The function interpolates most values.
//
// Parameters:
//   - dst: the function writes the envelope here.
//   - step: the distance between the values that the function calculates exactly. In the second half, the distance is two times
//     as large.
func (p *predictor) interpolated(dst []float32, step int) {
	middle := len(dst) / 2
	(&half{p, dst[:middle], false}).fill(step)
	(&half{p, dst[middle:], true}).fill(2 * step)
	interpolate(dst[middle-step:middle+1], dst[middle]) // This also changes the value in the middle.
	last := dst[len(dst)-2*step:]
	for i := range last {
		last[i] = last[0]
	}
}

// fill calculates the envelope of the half.
//
// Parameters:
//   - step: the distance between the values that the function calculates exactly.
func (h *half) fill(step int) {
	dst := h.dst
	for i := 0; i < len(dst); i += step {
		dst[i] = h.response(i)
	}
	for i := step; i <= len(dst)-2*step; i += step {
		if next, last := dst[i+step], dst[i-step]; float64(next+last) <= 1.95*float64(dst[i]) && next < last {
			// There is a peak near this position, thus one more value is necessary.
			dst[i-step/2] = h.response(i - step/2)
			interpolate(dst[i-step:i-step/2], dst[i-step/2])
			interpolate(dst[i-step/2:i], dst[i])
		} else {
			interpolate(dst[i-step:i], dst[i])
		}
	}
	interpolate(dst[len(dst)-2*step:len(dst)-step], dst[len(dst)-step])
}

// interpolate replaces all values after the first value with a straight line.
//
// Parameters:
//   - values: the values.
//   - end: the value at the end of the line, which is after the last value.
func interpolate(values []float32, end float32) {
	v := values[0]
	step := (end - v) / float32(len(values))
	for i := 1; i < len(values); i++ {
		v += step
		values[i] = v
	}
}
