// The Fourier transform of a square picture.
// Copyright (c) 2017 Paul B Mahol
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

// Ported to Go from libavfilter/vf_convolve.c and libavfilter/vf_fftdnoiz.c in FFmpeg 9.1.

package picture

import (
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/tx"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

// complex32 is a complex number of a spectrum.
type complex32 = tx.Complex[float32]

// spectrumTransform calculates the Fourier transform of a square. The rows of a spectrum are the columns of the picture.
type spectrumTransform struct {
	size             int // The width and the height of the square.
	forward, inverse *tx.Transform[float32]
	first, second    []complex32 // Memory for the steps between the input and the output.
}

// newSpectrumTransform makes the transform.
//
// Parameters:
//   - size: the width and the height of the square.
func newSpectrumTransform(size int) (*spectrumTransform, error) {
	forward, err := tx.New[float32](tx.FFT, size, false, 1, 0)
	if err != nil {
		return nil, err
	}
	inverse, err := tx.New[float32](tx.FFT, size, true, 1, 0)
	return &spectrumTransform{size, forward, inverse, make([]complex32, size*size), make([]complex32, size*size)}, err
}

// analyze calculates the spectrum.
//
// Parameters:
//   - dst: receives the spectrum.
//   - src: the square.
//   - rows: the number of rows to transform. The rows after them get the values of the last one.
func (t *spectrumTransform) analyze(dst, src []complex32, rows int) {
	size := t.size
	for y := range rows {
		t.forward.Complex(t.first[y*size:][:size], src[y*size:][:size], 1)
	}
	for y := rows; y < size; y++ {
		copy(t.first[y*size:][:size], t.first[(y-1)*size:])
	}
	transposeSquare(t.second, t.first, size)
	for x := range size {
		t.forward.Complex(dst[x*size:][:size], t.second[x*size:][:size], 1)
	}
}

// synthesize calculates the square from its spectrum.
//
// Parameters:
//   - dst: receives the rows. The function does not change the other rows.
//   - src: the spectrum.
//   - first, last: the first row to calculate, and the row after the last one.
func (t *spectrumTransform) synthesize(dst, src []complex32, first, last int) {
	size := t.size
	for x := range size {
		t.inverse.Complex(t.first[x*size:][:size], src[x*size:][:size], 1)
	}
	transposeSquare(t.second, t.first, size)
	for y := first; y < last; y++ {
		t.inverse.Complex(dst[y*size:][:size], t.second[y*size:][:size], 1)
	}
}

// transposeSquare exchanges the rows and the columns. It goes through the square in small blocks, because the rows of a large square
// do not fit in the cache.
//
// Parameters:
//   - dst: receives the square.
//   - src: the square.
//   - size: the width and the height.
func transposeSquare[T any](dst, src []T, size int) {
	const block = 8
	for top := 0; top < size; top += block {
		for left := 0; left < size; left += block {
			for y := top; y < min(top+block, size); y++ {
				row := src[y*size+left:][:min(block, size-left)]
				for i, v := range row {
					dst[(left+i)*size+y] = v
				}
			}
		}
	}
}

// loadFloats converts a row to numbers with a floating point.
//
// Parameters:
//   - dst: receives the numbers.
//   - row: the values of a picture.
//   - depth: the number of bits in a value.
func loadFloats(dst []float32, row []byte, depth int) {
	if depth > 8 {
		wordsToFloats.Best(dst, avutil.View[uint16](row))
	} else {
		bytesToFloats.Best(dst, row)
	}
}

// storeIntegers writes a row of a picture.
//
// Parameters:
//   - row: receives the values.
//   - depth: the number of bits in a value.
//   - value: returns a value. The function limits it to the range of the format.
func storeIntegers(row []byte, depth int, value func(x int) int32) {
	if depth > 8 {
		limit := int32(1)<<depth - 1
		for x := range avutil.View[uint16](row) {
			avutil.View[uint16](row)[x] = uint16(min(max(value(x), 0), limit))
		}
		return
	}
	for x := range row {
		row[x] = pixels.ClipUint8(int(value(x)))
	}
}
