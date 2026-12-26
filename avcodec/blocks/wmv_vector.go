// Vector code for the transform of Windows Media Video 8
// Copyright (c) 2002 The FFmpeg Project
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

// Ported to Go from libavcodec/wmv2dsp.c in FFmpeg 9.1.

//go:build goexperiment.simd && (amd64 || arm64)

package blocks

import "github.com/avsuite-go/ffmpeg/internal/vec"

func init() { InverseWMV.Add(vec.NameAVX2, inverseWMVAVX2, vec.HasAVX2()) }

// inverseWMVAVX2 is [inverseWMV] with vectors.
//
// Parameters: refer to inverseWMV.
func inverseWMVAVX2(b *Block) {
	var r wideRows
	r.load(b)
	r.transpose()
	r.inverseWMV(false)
	r.transpose()
	r.inverseWMV(true)
	r.store(b)
	vec.ClearUpperHalves()
}

// inverseWMV does the same as [wmvRotate] and [wmvJoin] for all columns.
//
// Parameters:
//   - isLast: true for the second step.
func (r *wideRows) inverseWMV(isLast bool) {
	const root = 181 // Refer to wmvJoin.
	a0, a4 := times(r[0].Add(r[4]), wmvFactor4), times(r[0].Sub(r[4]), wmvFactor4)
	a1 := times(r[1], wmvFactor1).Add(times(r[7], wmvFactor7))
	a2 := times(r[2], wmvFactor2).Add(times(r[6], wmvFactor6))
	a3 := times(r[5], wmvFactor3).Sub(times(r[3], wmvFactor5))
	a5 := times(r[5], wmvFactor5).Add(times(r[3], wmvFactor3))
	a6 := times(r[2], wmvFactor6).Sub(times(r[6], wmvFactor2))
	a7 := times(r[1], wmvFactor7).Sub(times(r[7], wmvFactor1))
	round := vec.BroadcastInt32x8(1 << 7)
	if isLast {
		// With fewer bits, the next sums and products fit in 32 bits.
		small := vec.BroadcastInt32x8(4)
		for _, a := range []*vec.Int32x8{&a1, &a2, &a3, &a5, &a6, &a7} {
			*a = a.Add(small).ShiftAllRight(3)
		}
		a0, a4 = a0.ShiftAllRight(3), a4.ShiftAllRight(3)
		round = vec.BroadcastInt32x8(1 << 13)
	}
	outer, inner, half := a1.Sub(a5), a7.Sub(a3), vec.BroadcastInt32x8(128)
	odd1 := times(outer.Add(inner), root).Add(half).ShiftAllRight(8)
	odd2 := times(outer.Sub(inner), root).Add(half).ShiftAllRight(8)
	odd0, odd3 := a1.Add(a5), a7.Add(a3)
	even0, even3 := a0.Add(a2).Add(round), a0.Sub(a2).Add(round)
	even1, even2 := a4.Add(a6).Add(round), a4.Sub(a6).Add(round)
	r[0], r[7] = endWMV(even0.Add(odd0), isLast), endWMV(even0.Sub(odd0), isLast)
	r[1], r[6] = endWMV(even1.Add(odd1), isLast), endWMV(even1.Sub(odd1), isLast)
	r[2], r[5] = endWMV(even2.Add(odd2), isLast), endWMV(even2.Sub(odd2), isLast)
	r[3], r[4] = endWMV(even3.Add(odd3), isLast), endWMV(even3.Sub(odd3), isLast)
}

// endWMV removes the additional bits of the products.
//
// Parameters:
//   - v: the values.
//   - isLast: refer to [wideRows.inverseWMV].
func endWMV(v vec.Int32x8, isLast bool) vec.Int32x8 {
	if isLast {
		return keepWords(v.ShiftAllRight(14))
	}
	return keepWords(v.ShiftAllRight(8))
}
