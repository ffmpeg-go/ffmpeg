// Assembly code for the picture scaler
// Copyright (C) 2001-2012 Michael Niedermayer <michaelni@gmx.at>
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

package swscale

import "simd/archsimd"

// The functions for the width have the same parameters:
//   - dst, src: the rows.
//   - positions, filters: the fields of [filterBank].
//   - groups: the number of groups of eight output samples. It is not zero.
//   - shift: refer to [scaleLine].

// scaleShortAsm is [scaleLine] for filters with [shortSize] coefficients.
//
//go:noescape
func scaleShortAsm(dst *int16, src *uint8, positions *int32, filters *int16, groups int, shift int)

// scaleEightAsm is [scaleLine] for filters with eight coefficients.
//
//go:noescape
func scaleEightAsm(dst *int16, src *uint8, positions *int32, filters *int16, groups int, shift int)

// mixBytesAsm is [mixBytes] for a multiple of 16 bytes.
//
// Parameters:
//   - size: the number of rows.
//   - width: the number of bytes. It is not zero.
//   - dst, lines, filter, bias, shift: refer to mixBytes.
//
//go:noescape
func mixBytesAsm(dst *uint8, lines *[]int16, filter *int16, bias *[8]int32, size, width, shift int)

// addAssembly adds the assembly code to the tables of functions.
func addAssembly() {
	supported := archsimd.X86.AVX2()
	scaleBytes.Add("asm", func(dst []int16, src []uint8, bank *filterBank, shift int) {
		scale, filters, size := scaleShortAsm, bank.short, shortSize
		if len(filters) == 0 {
			scale, filters, size = scaleEightAsm, bank.padded, vectorSize
		}
		if bank.size == 1 || bank.size > vectorSize {
			scaleBytesAVX2(dst, src, bank, shift)
			return
		}
		groups := bank.groupsBefore(len(dst), len(src)-size) / 8
		if groups > 0 {
			scale(&dst[0], &src[0], &bank.positions[0], &filters[0], groups, shift)
		}
		scaleRemainder(dst, src, bank, shift, 8*groups)
	}, supported)
	mixBytes.Add("asm", func(dst []byte, lines [][]int16, filter []int16, bias *[8]int32, shift int) {
		width := len(dst) &^ 15
		if len(filter) == 0 {
			width = 0
		}
		if width > 0 {
			for _, line := range lines[:len(filter)] {
				_ = line[:width]
			}
			mixBytesAsm(&dst[0], &lines[0], &filter[0], bias, len(filter), width, shift)
		}
		mixBytesPlain(dst[width:], rowsFrom(lines, width), filter, bias, shift)
	}, supported)
}
