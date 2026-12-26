// Conversion of vectors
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

//go:build goexperiment.simd

package pixels

import "simd/archsimd"

// LowBytes selects the lower bytes of the eight 16-bit values in a vector, for PermuteOrZero. The other bytes become zero.
var LowBytes = [16]int8{0, 2, 4, 6, 8, 10, 12, 14, -1, -1, -1, -1, -1, -1, -1, -1}

// highBytes does the same as [LowBytes], but the bytes go to the upper half.
var highBytes = [16]int8{-1, -1, -1, -1, -1, -1, -1, -1, 0, 2, 4, 6, 8, 10, 12, 14}

// ToBytes changes 16-bit values to bytes. All values must be from 0 to 255.
//
// Parameters:
//   - v: the values.
func ToBytes(v archsimd.Uint16x16) archsimd.Uint8x16 {
	low := v.GetLo().AsUint8x16().PermuteOrZero(archsimd.LoadInt8x16Array(&LowBytes))
	return low.Or(v.GetHi().AsUint8x16().PermuteOrZero(archsimd.LoadInt8x16Array(&highBytes)))
}

// LimitToBytes changes 16-bit values to bytes. It limits them to the range of a byte.
//
// Parameters:
//   - v: the values.
func LimitToBytes(v archsimd.Int16x16) archsimd.Uint8x16 {
	return ToBytes(v.Max(archsimd.BroadcastInt16x16(0)).Min(archsimd.BroadcastInt16x16(255)).ToBits())
}

// WordRows has eight rows with eight numbers of 16 bits.
type WordRows [8]archsimd.Int16x8

// Transpose exchanges the rows and the columns. Each step puts row n+4 between the numbers of row n.
func (r *WordRows) Transpose() {
	for range 3 {
		r[0], r[1], r[2], r[3], r[4], r[5], r[6], r[7] = r[0].InterleaveLo(r[4]), r[0].InterleaveHi(r[4]),
			r[1].InterleaveLo(r[5]), r[1].InterleaveHi(r[5]), r[2].InterleaveLo(r[6]), r[2].InterleaveHi(r[6]),
			r[3].InterleaveLo(r[7]), r[3].InterleaveHi(r[7])
	}
}
