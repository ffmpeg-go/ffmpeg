// Vector versions of the inverse transform for samples with more than 8 bits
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

// Ported to Go from libavcodec/simple_idct_template.c in FFmpeg 9.1.

//go:build goexperiment.simd

package blocks

import "simd/archsimd"

func init() {
	hasAVX2 := archsimd.X86.AVX2()
	WriteDeep.Add("avx2", writeDeepAVX2, hasAVX2)
	InverseWide.Add("avx2", inverseWideAVX2, hasAVX2)
}

// writeDeepAVX2 is [writeDeep] with vectors.
//
// Parameters: refer to [DeepTransform.Write].
func writeDeepAVX2(t *DeepTransform, dst []uint16, stride int, b *Block) {
	// The compiler clears the arrays with instructions that are slow between vector operations, thus this is first.
	var r, factors wideRows
	r.load(b)
	factors.repeat(&t.factors)
	r.transpose()
	mean := r[0]
	others := r[1].Or(r[2]).Or(r[3]).Or(r[4]).Or(r[5]).Or(r[6]).Or(r[7])
	r.inverseDeep(&factors, archsimd.BroadcastInt32x8(1<<(t.rowShift-1)), archsimd.BroadcastUint32x8(uint32(t.rowShift)))
	for i := range r {
		r[i] = keepWords(r[i])
	}
	if t.halfMean {
		one := archsimd.BroadcastInt32x8(1)
		mean = mean.Add(one).ShiftAllRight(1)
		hasOnlyMean := others.Equal(archsimd.Int32x8{})
		for i := range r {
			r[i] = mean.IfElse(hasOnlyMean, r[i])
		}
	}
	r.transpose()
	if t.bias != 0 {
		r[0] = keepWords(r[0].Add(archsimd.BroadcastInt32x8(int32(t.bias))))
	}
	r.inverseDeep(&factors, archsimd.BroadcastInt32x8(t.columnRound()), archsimd.BroadcastUint32x8(uint32(t.columnShift)))
	smallest, largest := archsimd.BroadcastInt32x8(t.margin), archsimd.BroadcastInt32x8(t.largest())
	for y := 0; y < 8; y += 2 {
		above, below := r[y].Max(smallest).Min(largest), r[y+1].Max(smallest).Min(largest)
		pair := above.ConcatPermute128Scalars(0, 2, below).SaturateToUint16ConcatGrouped(above.ConcatPermute128Scalars(1, 3, below))
		pair.GetLo().Store(dst[y*stride:])
		pair.GetHi().Store(dst[(y+1)*stride:])
	}
	archsimd.ClearAVXUpperBits()
}

// inverseWideAVX2 is [inverseWide] with vectors.
//
// Parameters: refer to [DeepTransform.InverseWide].
func inverseWideAVX2(t *DeepTransform, b *[64]int32) {
	var r, factors wideRows
	for i := range r {
		r[i] = archsimd.LoadInt32x8(b[i*8:])
	}
	factors.repeat(&t.factors)
	r.transpose()
	r.inverseDeep(&factors, archsimd.BroadcastInt32x8(1<<(t.rowShift-1)), archsimd.BroadcastUint32x8(uint32(t.rowShift)))
	r.transpose()
	r.inverseDeep(&factors, archsimd.BroadcastInt32x8(t.columnRound()), archsimd.BroadcastUint32x8(uint32(t.columnShift)))
	for i := range r {
		r[i].Store(b[i*8:])
	}
	archsimd.ClearAVXUpperBits()
}

// repeat puts one number in all values of each row.
//
// Parameters:
//   - values: the numbers.
func (r *wideRows) repeat(values *[8]int32) {
	for i := range r {
		r[i] = archsimd.BroadcastInt32x8(values[i])
	}
}

// inverseDeep does the same as [deepLine] for all columns, and removes the additional bits.
//
// Parameters:
//   - w: the factors of the transform. The parameters are vectors, because the compiler saves a number in a vector register with an
//     instruction that is slow between vector operations.
//   - round: refer to deepLine.
//   - shift: the number of additional bits.
func (r *wideRows) inverseDeep(w *wideRows, round archsimd.Int32x8, shift archsimd.Uint32x8) {
	mean, other := r[0].Mul(w[4]).Add(round), r[4].Mul(w[4])
	outer, inner := mean.Add(other), mean.Sub(other)
	a, b := r[2].Mul(w[2]).Add(r[6].Mul(w[6])), r[2].Mul(w[6]).Sub(r[6].Mul(w[2]))
	even0, even1, even2, even3 := outer.Add(a), inner.Add(b), inner.Sub(b), outer.Sub(a)
	odd0 := r[1].Mul(w[1]).Add(r[3].Mul(w[3])).Add(r[5].Mul(w[5])).Add(r[7].Mul(w[7]))
	odd1 := r[1].Mul(w[3]).Sub(r[3].Mul(w[7])).Sub(r[5].Mul(w[1])).Sub(r[7].Mul(w[5]))
	odd2 := r[1].Mul(w[5]).Sub(r[3].Mul(w[1])).Add(r[5].Mul(w[7])).Add(r[7].Mul(w[3]))
	odd3 := r[1].Mul(w[7]).Sub(r[3].Mul(w[5])).Add(r[5].Mul(w[3])).Sub(r[7].Mul(w[1]))
	r[0], r[7] = even0.Add(odd0).ShiftRight(shift), even0.Sub(odd0).ShiftRight(shift)
	r[1], r[6] = even1.Add(odd1).ShiftRight(shift), even1.Sub(odd1).ShiftRight(shift)
	r[2], r[5] = even2.Add(odd2).ShiftRight(shift), even2.Sub(odd2).ShiftRight(shift)
	r[3], r[4] = even3.Add(odd3).ShiftRight(shift), even3.Sub(odd3).ShiftRight(shift)
}
