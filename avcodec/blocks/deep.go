// Inverse transforms for samples with more than 8 bits
// Copyright (c) 2001 Michael Niedermayer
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

// Ported to Go from libavcodec/simple_idct_template.c and libavcodec/simple_idct.c in FFmpeg 9.1.

package blocks

// DeepTransform is an inverse transform for samples with more than 8 bits.
type DeepTransform struct {
	factors               [8]int32 // The factor of index i is the cosine of i*pi/16. The first one is not used.
	rowShift, columnShift uint
	halfMean              bool // A row that has only the first coefficient uses one half of it.
	depth                 int
}

// These are the transforms for each number of bits.
var (
	Deep10 = DeepTransform{[8]int32{0, 22725, 21407, 19265, 16384, 12873, 8867, 4520}, 12, 19, false, 10}
	Deep12 = DeepTransform{[8]int32{0, 45451, 42813, 38531, 32767, 25746, 17734, 9041}, 16, 17, true, 12}
)

// StudioTransform is the inverse transform for the 10-bit samples of the MPEG-4 profile for studios. The coefficients have more
// than 16 bits, thus the rows keep fewer fraction bits.
var StudioTransform = DeepTransform{Deep10.factors, 13, 21, false, 10}

// coefficient is a type for a coefficient.
type coefficient interface{ int16 | int32 }

// deepLine transforms one row or column. The results are not rounded or shifted.
//
// Parameters:
//   - w: the factors. Refer to [DeepTransform].
//   - v: the coefficients.
//   - step: the distance between two coefficients.
//   - round: the function adds this number to the sums.
func deepLine[C coefficient](w *[8]int32, v []C, step int, round int32) (sums, differences [4]int32) {
	_ = v[7*step]
	c0, c1, c2, c3 := int32(v[0]), int32(v[step]), int32(v[2*step]), int32(v[3*step])
	c4, c5, c6, c7 := int32(v[4*step]), int32(v[5*step]), int32(v[6*step]), int32(v[7*step])
	mean, other := w[4]*c0+round, w[4]*c4
	sums = [4]int32{
		mean + other + w[2]*c2 + w[6]*c6,
		mean - other + w[6]*c2 - w[2]*c6,
		mean - other - w[6]*c2 + w[2]*c6,
		mean + other - w[2]*c2 - w[6]*c6,
	}
	odd := [4]int32{
		w[1]*c1 + w[3]*c3 + w[5]*c5 + w[7]*c7,
		w[3]*c1 - w[7]*c3 - w[1]*c5 - w[5]*c7,
		w[5]*c1 - w[1]*c3 + w[7]*c5 + w[3]*c7,
		w[7]*c1 - w[5]*c3 + w[3]*c5 - w[1]*c7,
	}
	for i, v := range odd {
		sums[i], differences[i] = sums[i]+v, sums[i]-v
	}
	return sums, differences
}

// Write transforms a block and writes the samples. The block changes.
//
// Parameters:
//   - dst: the samples.
//   - stride: the distance between two rows in dst, in samples.
//   - b: the coefficients.
func (t *DeepTransform) Write(dst []uint16, stride int, b *Block) { writeDeep(t, dst, stride, b) }

// WriteWide is [DeepTransform.Write] for coefficients with more than 16 bits.
//
// Parameters: refer to Write.
func (t *DeepTransform) WriteWide(dst []uint16, stride int, b *[64]int32) {
	writeDeep(t, dst, stride, b)
}

// writeDeep transforms a block and writes the samples.
//
// Parameters: refer to [DeepTransform.Write].
func writeDeep[C coefficient](t *DeepTransform, dst []uint16, stride int, b *[64]C) {
	for y := range 8 {
		row := b[y*8:][:8]
		if t.halfMean && row[1]|row[2]|row[3]|row[4]|row[5]|row[6]|row[7] == 0 {
			mean := C((int32(row[0]) + 1) >> 1)
			for x := range row {
				row[x] = mean
			}
			continue
		}
		sums, differences := deepLine(&t.factors, row, 1, 1<<(t.rowShift-1))
		for i := range sums {
			row[i], row[7-i] = C(sums[i]>>t.rowShift), C(differences[i]>>t.rowShift)
		}
	}
	largest := int32(1)<<uint(t.depth) - 1
	round := int32(1) << (t.columnShift - 1) / t.factors[4] * t.factors[4]
	for x := range 8 {
		sums, differences := deepLine(&t.factors, b[x:], 8, round)
		for i := range sums {
			dst[i*stride+x] = uint16(min(max(sums[i]>>t.columnShift, 0), largest))
			dst[(7-i)*stride+x] = uint16(min(max(differences[i]>>t.columnShift, 0), largest))
		}
	}
}
