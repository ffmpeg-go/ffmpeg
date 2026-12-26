// Native Vorbis encoder
// Copyright (c) 2006 Oded Shimon <ods15@ods15.dyndns.org>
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

// Ported to Go from libavcodec/vorbisenc.c in FFmpeg 9.1.

package vorbis

import (
	"math"

	"github.com/avsuite-go/ffmpeg/internal/bitio"
	"github.com/avsuite-go/ffmpeg/internal/kernel"
)

// encoderCodebook is a codebook of the encoder.
type encoderCodebook struct {
	*codebookTable
	codes []uint32

	// These fields are for the search of the nearest vector. They contain only the vectors whose codes exist.
	numbers []int     // The code of each vector.
	stride  int       // The number of vectors that the memory has space for. It is a multiple of 8.
	columns []float32 // The first value of all vectors, then the second value, and so on.
	halves  []float32 // The half of the square of the length of each vector.
}

// newEncoderCodebook prepares a codebook.
//
// Parameters:
//   - t: the table with the codebook.
func newEncoderCodebook(t *codebookTable) (*encoderCodebook, error) {
	b := &encoderCodebook{codebookTable: t}
	var err error
	if b.codes, err = assignCodes(t.lengths); err != nil || t.step == 0 {
		return b, err
	}
	for code, length := range t.lengths {
		if length > 0 {
			b.numbers = append(b.numbers, code)
		}
	}
	b.stride = (len(b.numbers) + 7) &^ 7
	b.columns, b.halves = make([]float32, b.stride*t.dimensions), make([]float32, b.stride)
	for i := range b.halves {
		if i >= len(b.numbers) {
			b.halves[i] = float32(math.Inf(1)) // The search never selects it.
			continue
		}
		position, values := b.numbers[i], b.valueCount()
		for j := range t.dimensions {
			v := t.lowest + float32(float32(valueAt(position%values, values))*t.step)
			b.columns[j*b.stride+i] = v
			b.halves[i] += float32(v * v)
			position /= values
		}
		b.halves[i] /= 2
	}
	return b, nil
}

// valueCount returns the number of different values in the vectors.
func (t *codebookTable) valueCount() int { return rootOf(t.entries, t.dimensions) }

// valueAt returns the position of a value on the scale from the lowest value. The values start in the center, and each of the
// next ones has a larger distance from it.
//
// Parameters:
//   - i: the index of the value.
//   - count: the number of values.
func valueAt(i, count int) int {
	center := (count - 1) / 2
	if i%2 != 0 {
		return center - (i+1)/2
	}
	return center + i/2
}

// write writes a code.
//
// Parameters:
//   - w: the writer.
//   - code: the number of the code.
func (b *encoderCodebook) write(w *bitio.LittleWriter, code int) {
	w.Bits(int(b.lengths[code]), b.codes[code])
}

// writeNearest writes the code of the nearest vector, and subtracts this vector.
//
// Parameters:
//   - w: the writer.
//   - v: the vector.
func (b *encoderCodebook) writeNearest(w *bitio.LittleWriter, v []float32) {
	i := nearest.Best(b.columns, b.halves, v)
	b.write(w, b.numbers[i])
	for j := range v {
		v[j] -= b.columns[j*b.stride+i]
	}
}

// nearest finds the vector of a codebook that has the smallest distance to a vector. If several have the same distance, it is
// the first one. The parameters are:
//   - columns: refer to [encoderCodebook].
//   - halves: refer to [encoderCodebook].
//   - v: the vector.
var nearest = kernel.New(nearestPlain)

// nearestPlain is the plain version of [nearest].
func nearestPlain(columns, halves, v []float32) int {
	stride, best, smallest := len(halves), 0, float32(math.MaxFloat32)
	for i, distance := range halves {
		// The square of v is the same for all vectors. Thus the function ignores it.
		for j, x := range v {
			distance -= float32(columns[j*stride+i] * x)
		}
		if distance < smallest {
			best, smallest = i, distance
		}
	}
	return best
}
