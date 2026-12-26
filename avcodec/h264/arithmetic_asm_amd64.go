// H.264: assembly code for arithmetic decoding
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

//go:build ffasm && goexperiment.simd

package h264

import "simd/archsimd"

// hasBMI2 tells if the processor can run the assembly code. All processors with AVX2 also have BMI2 and LZCNT.
var hasBMI2 = archsimd.X86.AVX2()

// positionsReserve is the number of bytes that positionsBMI2 can read. A block has no more than 126 symbols, and each symbol
// uses no more than 7 bits.
const positionsReserve = 126

// positionsBMI2 is [arithmetic.positionsPlain] in assembly. It does not find the end of the data.
//
// Parameters:
//   - a: the decoder.
//   - significant, last: the first contexts.
//   - offsets, length, ends: the offsets of the contexts and their number.
//   - to: the function writes the positions here.
//
//go:noescape
func positionsBMI2(a *arithmetic, significant, last *uint8, offsets *uint8, length int, ends *uint8, to *uint8) int

// positions is [arithmetic.positionsPlain] in assembly, if the processor supports it.
//
// Parameters: refer to positionsPlain.
func (a *arithmetic) positions(significant, last int, offsets, ends []uint8, to *[64]uint8) int {
	if !hasBMI2 || a.next+positionsReserve > len(a.data) || len(offsets) == 0 {
		return a.positionsPlain(significant, last, offsets, ends, to)
	}
	ends = ends[:len(offsets)]
	return positionsBMI2(a, &a.states[significant], &a.states[last], &offsets[0], len(offsets), &ends[0], &to[0])
}
