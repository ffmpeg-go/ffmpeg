// Bluetooth low-complexity, subband codec (SBC)
//
// Copyright (C) 2017  Aurelien Jacobs <aurel@gnuage.org>
// Copyright (C) 2012-2013  Intel Corporation
// Copyright (C) 2008-2010  Nokia Corporation
// Copyright (C) 2004-2010  Marcel Holtmann <marcel@holtmann.org>
// Copyright (C) 2004-2005  Henryk Ploetz <henryk@ploetzli.ch>
// Copyright (C) 2005-2008  Brad Midgley <bmidgley@xmission.com>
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

// Ported to Go from libavcodec/sbcdec.c in FFmpeg 9.1.

package sbc

const (
	taps       = 10 // The number of coefficients for each output sample.
	memorySize = 2 * maxBands * taps
)

// shape contains the parameters of the filter for a number of bands.
type shape struct {
	bands     int
	matrix    []int32 // The coefficients of the transform, one row after the other.
	even, odd []int32 // The coefficients of the window: 5 for each output sample.
}

// The parameters of the filter for 4 bands and for 8 bands.
var (
	shape4 = shape{4, matrix4[:], even4[:], odd4[:]}
	shape8 = shape{8, matrix8[:], even8[:], odd8[:]}
)

// filter makes the samples of a channel from the samples of the bands. The memory has the outputs of the last 10 transforms.
type filter struct {
	memory  [memorySize + taps]int32
	offsets [2 * maxBands]int // The position of the newest output, for each output of the transform.
}

// init sets the initial positions.
func (f *filter) init() {
	for i := range f.offsets {
		f.offsets[i] = taps * (i + 1)
	}
}

// synthesize calculates one sample for each band.
//
// Parameters:
//   - out: the samples.
//   - in: the samples of the bands.
func (f *filter) synthesize(out []int16, in []int32) {
	s := &shape4
	if len(in) == 8 {
		s = &shape8
	}
	size := 2 * s.bands * taps // The part of the memory that this number of bands uses.
	var outputs [2 * maxBands]int32
	for i := range outputs[:2*s.bands] {
		if same := 3*s.bands - i; same < i {
			outputs[i] = outputs[same] // The last rows of the matrix are the same as those before them, in the opposite sequence.
		} else {
			outputs[i] = product(s.matrix[i*s.bands:][:s.bands], in) >> 15
		}
		if f.offsets[i]--; f.offsets[i] < 0 {
			f.offsets[i] = size - 1
			copy(f.memory[size:], f.memory[:taps-1])
		}
		f.memory[f.offsets[i]] = outputs[i]
	}
	for i := range out {
		a, b := (*[taps]int32)(f.memory[f.offsets[i]:]), (*[taps]int32)(f.memory[f.offsets[i+s.bands]:])
		even, odd := (*[taps / 2]int32)(s.even[taps/2*i:]), (*[taps / 2]int32)(s.odd[taps/2*i:])
		sum := a[0]*even[0] + b[1]*odd[0] + a[2]*even[1] + b[3]*odd[1] + a[4]*even[2] + b[5]*odd[2] +
			a[6]*even[3] + b[7]*odd[3] + a[8]*even[4] + b[9]*odd[4]
		out[i] = int16(min(max(sum>>15, -1<<15), 1<<15-1))
	}
}

// product returns the sum of the products of two lists.
//
// Parameters:
//   - a, b: the lists, with 4 or 8 numbers.
func product(a, b []int32) (sum int32) {
	for ; len(a) >= 4 && len(b) >= 4; a, b = a[4:], b[4:] {
		sum += a[0]*b[0] + a[1]*b[1] + a[2]*b[2] + a[3]*b[3]
	}
	return sum
}
