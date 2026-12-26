// The inverse wavelet transforms of JPEG 2000
// Copyright (c) 2007 Kamil Nowosad
// Copyright (c) 2013 Nicolas Bertrand <nicoinattendu@gmail.com>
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

// Ported to Go from libavcodec/jpeg2000dwt.c in FFmpeg 9.1.

package jpeg2000

import "github.com/avsuite-go/ffmpeg/internal/kernel"

// A number is the type of a coefficient.
type number interface{ float32 | int32 }

// A lifting adds a function of two groups of coefficients to a third group. The groups a and b must not be shorter than dst.
type lifting[T number] func(dst, a, b []T)

// These are the steps of the transforms. Each step changes the coefficients of one frequency with their neighbors of the other
// frequency. The first step is for the low frequency, and then they alternate.
var (
	// The 9/7 transform with floating-point numbers has only different factors.
	liftFloat = kernel.New(liftFloatPlain)

	liftIntegerLow  = kernel.New(liftIntegerLowPlain)
	liftIntegerHigh = kernel.New(liftIntegerHighPlain)
)

// floatFactors are the factors of the steps with floating-point numbers.
var floatFactors = [4]float32{-0.443506852043971, -0.882911075530934, 0.052980118572961, 1.586134342059924}

// A wavelet is an inverse transform.
type wavelet[T number] struct {
	steps  []lifting[T]
	single func(v T, isHigh bool) T // Calculates the result if there is only one coefficient.
}

// floatWavelet is the 9/7 transform with floating-point numbers.
func floatWavelet() *wavelet[float32] {
	w := &wavelet[float32]{single: func(v float32, isHigh bool) float32 {
		if isHigh {
			return v * (lowFactor / 2)
		}
		return v * highFactor
	}}
	lift := liftFloat.Best
	for _, factor := range floatFactors {
		w.steps = append(w.steps, func(dst, a, b []float32) { lift(dst, a, b, factor) })
	}
	return w
}

// integerWavelet is the 5/3 transform.
func integerWavelet() *wavelet[int32] {
	return &wavelet[int32]{
		steps: []lifting[int32]{liftIntegerLow.Best, liftIntegerHigh.Best},
		single: func(v int32, isHigh bool) int32 {
			if isHigh {
				return v >> 1
			}
			return v
		},
	}
}

// fixedWavelet is the 9/7 transform with integers.
func fixedWavelet() *wavelet[int32] {
	const half = 1 << 15
	step := func(factor, round int64) lifting[int32] {
		return func(dst, a, b []int32) {
			for i := range dst {
				dst[i] += int32((factor*(int64(a[i])+int64(b[i])) + round) >> 16)
			}
		}
	}
	return &wavelet[int32]{
		// A different rounding makes the first two steps equal to a subtraction of the usual value.
		steps: []lifting[int32]{step(-29066, half-1), step(-57862, half-1), step(3472, half), step(103949, half)},
		single: func(v int32, isHigh bool) int32 {
			if isHigh {
				return int32((int64(v)*80621 + 1<<16) >> 17)
			}
			return int32((int64(v)*53274 + half) >> 16)
		},
	}
}

// liftFloatPlain adds the product of a factor and a sum.
//
// Parameters:
//   - dst: the group to change.
//   - a, b: the neighbors.
//   - factor: the factor.
func liftFloatPlain(dst, a, b []float32, factor float32) {
	a, b = a[:len(dst)], b[:len(dst)]
	for i := range dst {
		dst[i] += float32(factor * (a[i] + b[i]))
	}
}

// liftIntegerLowPlain is the first step of the 5/3 transform. Refer to [lifting].
func liftIntegerLowPlain(dst, a, b []int32) {
	a, b = a[:len(dst)], b[:len(dst)]
	for i := range dst {
		dst[i] -= (a[i] + b[i] + 2) >> 2
	}
}

// liftIntegerHighPlain is the second step of the 5/3 transform. Refer to [lifting].
func liftIntegerHighPlain(dst, a, b []int32) {
	a, b = a[:len(dst)], b[:len(dst)]
	for i := range dst {
		dst[i] += (a[i] + b[i]) >> 1
	}
}

// A plane has the coefficients of a component. In each direction, the ones for the low frequency are first.
type plane[T number] struct {
	data   []T
	stride int
}

// transformRows does the horizontal transform.
//
// Parameters:
//   - p: the coefficients.
//   - a: the area of the resolution level that is the result.
//   - from, to: the first row and the row after the last one.
func (w *wavelet[T]) transformRows(p plane[T], a area, from, to int) {
	width, odd := a.width(), a.left&1
	lowCount := (width + 1 - odd) / 2
	if width == 1 {
		for y := from; y < to; y++ {
			p.data[y*p.stride] = w.single(p.data[y*p.stride], odd != 0)
		}
		return
	}
	// There is a neighbor before and after the coefficients of each frequency.
	line := make([]T, width+4)
	low, high := line[:lowCount+2], line[lowCount+2:]
	for y := from; y < to; y++ {
		row := p.data[y*p.stride:][:width]
		copy(low[1:], row[:lowCount])
		copy(high[1:], row[lowCount:])
		for i, lift := range w.steps {
			if i&1 == 0 {
				mirror(high)
				lift(low[1:len(low)-1], high[odd:], high[odd+1:])
			} else {
				mirror(low)
				lift(high[1:len(high)-1], low[1-odd:], low[2-odd:])
			}
		}
		first, second := low[1:len(low)-1], high[1:len(high)-1]
		if odd != 0 {
			first, second = second, first
		}
		interleave(row, first, second)
	}
}

// mirror sets the neighbors at the ends of a line.
//
// Parameters:
//   - line: the coefficients with one more on each side.
func mirror[T number](line []T) { line[0], line[len(line)-1] = line[1], line[len(line)-2] }

// interleave puts the values of two slices in one slice.
//
// Parameters:
//   - dst: the result.
//   - first: the values with an even index.
//   - second: the values with an odd index.
func interleave[T number](dst, first, second []T) {
	n := len(dst) / 2
	a, b, out := first[:n], second[:n], dst[:2*n]
	for i := range a {
		out[2*i], out[2*i+1] = a[i], b[i]
	}
	if len(dst)&1 != 0 {
		dst[2*n] = first[n]
	}
}

// transformColumns does the vertical transform.
//
// Parameters:
//   - p: the coefficients.
//   - a: the area of the resolution level that is the result.
//   - from, to: the first column and the column after the last one.
//   - scratch: memory for the coefficients in these columns.
func (w *wavelet[T]) transformColumns(p plane[T], a area, from, to int, scratch []T) {
	height, odd, width := a.height(), a.top&1, to-from
	if height == 1 {
		for x := from; x < to; x++ {
			p.data[x] = w.single(p.data[x], odd != 0)
		}
		return
	}
	lowCount := (height + 1 - odd) / 2
	row := func(y int) []T { return scratch[y*width:][:width] }
	for y := range height {
		target := 2*y + odd
		if y >= lowCount {
			target = 2*(y-lowCount) + 1 - odd
		}
		copy(row(target), p.data[y*p.stride+from:])
	}
	for i, lift := range w.steps {
		for y := (i + odd) & 1; y < height; y += 2 {
			before, after := y-1, y+1
			if before < 0 {
				before = after
			}
			if after == height {
				after = before
			}
			lift(row(y), row(before), row(after))
		}
	}
	for y := range height {
		copy(p.data[y*p.stride+from:][:width], row(y))
	}
}
