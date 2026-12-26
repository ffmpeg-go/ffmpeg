// VP9: assembly code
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

package vp9

import (
	"simd/archsimd"

	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

// filterRowsAsm is [filterRowsAVX2] in assembly.
//
// Parameters: refer to filterRowsAVX2.
//
//go:noescape
func filterRowsAsm(dst, src *uint8, dstStride, srcStride, width, height int, f *tapPairs, mix bool)

// filterColumnsAsm is [filterColumnsAVX2] in assembly.
//
// Parameters: refer to filterRowsAVX2.
//
//go:noescape
func filterColumnsAsm(dst, src *uint8, dstStride, srcStride, width, height int, f *tapPairs, mix bool)

// addAssembly adds the assembly code to the table of functions.
func addAssembly() {
	k := byteKernels.Best
	k.filter = filterBlockAsm
	byteKernels.Add("asm", k, archsimd.X86.AVX2())
}

// filterBlockAsm is [filterBlock] in assembly.
//
// Parameters: refer to filterFunc.
func filterBlockAsm(dst, src area[uint8], step, width, height int, f *taps, mix bool, most int32) {
	total := (width + vectorSize - 1) &^ (vectorSize - 1)
	if !canRead(src, 7*step+total, height) {
		filterBlock(dst, src, step, width, height, f, mix, most)
		return
	}
	pixels.PrepareSmallVectors()
	var pairs tapPairs
	pairs.set(f)
	filter := filterRowsAsm
	if step != 1 {
		filter = filterColumnsAsm
	}
	for x := 0; x < width; x += vectorSize {
		filter(&dst.pix[x], &src.pix[x], dst.stride, src.stride, min(width, vectorSize), height, &pairs, mix)
	}
	archsimd.ClearAVXUpperBits()
}
