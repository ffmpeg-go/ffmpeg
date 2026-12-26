// H.264 video decoder: assembly code for samples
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

import (
	"simd/archsimd"
	"unsafe"
)

// The functions for motion have the same parameters:
//   - dst, src: the first samples. For a filter, src is two samples before the block, in the direction of the filter.
//   - dstStride, srcStride: the distances between two rows.
//   - width: 16, 8, 4 or 2.
//   - height: the number of rows.

// horizontalAsm is [halfHorizontal] in assembly. It reads 21 samples of each row.
//
//go:noescape
func horizontalAsm(dst, src *uint8, dstStride, srcStride, width, height int)

// verticalAsm is [halfVertical] in assembly. It reads at least 8 samples of each row.
//
//go:noescape
func verticalAsm(dst, src *uint8, dstStride, srcStride, width, height int)

// bothAsm is [halfBoth] in assembly. It reads 21 samples of each row.
//
//go:noescape
func bothAsm(dst, src *uint8, dstStride, srcStride, width, height int)

// copyAsm is [copyBlock] in assembly.
//
//go:noescape
func copyAsm(dst, src *uint8, dstStride, srcStride, width, height int)

// meanAsm is [meanBlock] in assembly.
//
//go:noescape
func meanAsm(dst, src *uint8, dstStride, srcStride, width, height int)

// chromaAsm is [moveChroma] in assembly. It reads 9 samples of each row and one more row. The width is not more than 8.
//
//go:noescape
func chromaAsm(dst, src *uint8, dstStride, srcStride, width, height, x, y int)

// addTransform8Asm is [addTransform8x8] in assembly.
//
//go:noescape
func addTransform8Asm(pix *uint8, stride int, block *[64]int32)

// addTransform4Asm is [addTransform4x4] in assembly.
//
//go:noescape
func addTransform4Asm(pix *uint8, stride int, block *[16]int32)

// addMeanAsm adds and subtracts a value, with limits, for a block with n rows and n columns.
//
//go:noescape
func addMeanAsm(pix *uint8, stride, n int, more, less uint8)

// The functions for the edges have the same parameters:
//   - pix: the first sample after the edge.
//   - stride: the distance between two rows.
//   - l: the thresholds. Alpha and beta are not zero.

// lumaBetweenRows is [deblockLuma] for 16 samples.
//
//go:noescape
func lumaBetweenRows(pix *uint8, stride int, l *limits)

// lumaBetweenColumns is lumaBetweenRows for an edge between two columns. It reads the 4 samples at each side.
//
//go:noescape
func lumaBetweenColumns(pix *uint8, stride int, l *limits)

// chromaBetweenRows is [deblockChroma] for 8 samples.
//
//go:noescape
func chromaBetweenRows(pix *uint8, stride int, l *limits)

// chromaBetweenColumns is chromaBetweenRows for an edge between two columns.
//
//go:noescape
func chromaBetweenColumns(pix *uint8, stride int, l *limits)

// addAssembly adds the assembly code to the table of functions.
func addAssembly() {
	byteKernels.Add("asm", kernels[uint8]{
		halfHorizontal: halfHorizontalAsm,
		halfVertical:   halfVerticalAsm,
		halfBoth:       halfBothAsm,
		copy:           copyBlockAsm,
		mean:           meanBlockAsm,
		moveChroma:     moveChromaAsm,
		deblockLuma:    deblockLumaAsm,
		deblockChroma:  deblockChromaAsm,
		addTransform4:  addTransform4x4Asm,
		addTransform8:  addTransform8x8Asm,
		addMean:        addMeanBlockAsm,
		weigh:          weighBlockAVX2,
	}, archsimd.X86.AVX2())
}

// first examines the size of a block and returns the address of its first sample.
//
// Parameters:
//   - b: the block.
//   - width, height: the size.
func first(b block[uint8], width, height int) *uint8 {
	if b.stride < 0 || height <= 0 || !canRead(b, width, height) {
		panic("h264: the block is larger than its samples")
	}
	return unsafe.SliceData(b.pix)
}

// The functions below call the assembly directly, because the size of the input is different for each of them. Their parameters
// are the same as for the plain functions. At the end of a picture, where the vectors do not fit, they call these functions.

// halfHorizontalAsm calls [horizontalAsm].
func halfHorizontalAsm(dst, src block[uint8], width, height int, most int32) {
	if !canRead(src, vectorSize+5, height) {
		halfHorizontal(dst, src, width, height, most)
		return
	}
	horizontalAsm(first(dst, width, height), first(src, vectorSize+5, height), dst.stride, src.stride, width, height)
}

// halfVerticalAsm calls [verticalAsm].
func halfVerticalAsm(dst, src block[uint8], width, height int, most int32) {
	if !canRead(src, max(width, 8), height+5) {
		halfVertical(dst, src, width, height, most)
		return
	}
	verticalAsm(first(dst, width, height), first(src, max(width, 8), height+5), dst.stride, src.stride, width, height)
}

// halfBothAsm calls [bothAsm].
func halfBothAsm(dst, src block[uint8], width, height int, most int32) {
	if !canRead(src, vectorSize+5, height+5) {
		halfBoth(dst, src, width, height, most)
		return
	}
	bothAsm(first(dst, width, height), first(src, vectorSize+5, height+5), dst.stride, src.stride, width, height)
}

// copyBlockAsm calls [copyAsm].
func copyBlockAsm(dst, src block[uint8], width, height int) {
	copyAsm(first(dst, width, height), first(src, width, height), dst.stride, src.stride, width, height)
}

// meanBlockAsm calls [meanAsm].
func meanBlockAsm(dst, src block[uint8], width, height int) {
	meanAsm(first(dst, width, height), first(src, width, height), dst.stride, src.stride, width, height)
}

// moveChromaAsm calls [chromaAsm].
func moveChromaAsm(dst, src block[uint8], width, height, x, y int) {
	switch {
	case x|y == 0:
		copyBlockAsm(dst, src, width, height)
	case width > 8 || !canRead(src, 9, height+1):
		moveChroma(dst, src, width, height, x, y)
	default:
		chromaAsm(first(dst, width, height), first(src, 9, height+1), dst.stride, src.stride, width, height, x, y)
	}
}

// addTransform8x8Asm calls [addTransform8Asm].
func addTransform8x8Asm(pix []uint8, stride int, coefficients *[64]int32, _ int32) {
	addTransform8Asm(first(block[uint8]{pix, stride}, 8, 8), stride, coefficients)
}

// addTransform4x4Asm calls [addTransform4Asm].
func addTransform4x4Asm(pix []uint8, stride int, coefficients *[16]int32, _ int32) {
	addTransform4Asm(first(block[uint8]{pix, stride}, 4, 4), stride, coefficients)
}

// addMeanBlockAsm calls [addMeanAsm].
func addMeanBlockAsm(pix []uint8, stride, n int, value *int32, _ int32) {
	mean := (*value + 32) >> 6
	*value = 0
	addMeanAsm(first(block[uint8]{pix, stride}, n, n), stride, n, uint8(min(max(mean, 0), 255)), uint8(min(max(-mean, 0), 255)))
}

// deblockLumaAsm calls [lumaBetweenRows] or [lumaBetweenColumns].
func deblockLumaAsm(pix []uint8, e edge, l *limits, most int32) {
	if e.run != 4 || l.alpha <= 0 || l.beta <= 0 || e.at < 4*e.across || e.at+3*e.across+15*e.along >= len(pix) {
		deblockLuma(pix, e, l, most)
	} else if e.across == 1 {
		lumaBetweenColumns(&pix[e.at], e.along, l)
	} else {
		lumaBetweenRows(&pix[e.at], e.across, l)
	}
}

// deblockChromaAsm calls [chromaBetweenRows] or [chromaBetweenColumns].
func deblockChromaAsm(pix []uint8, e edge, l *limits, most int32) {
	if e.run != 2 || l.alpha <= 0 || l.beta <= 0 || e.at < 2*e.across || e.at+e.across+7*e.along >= len(pix) {
		deblockChroma(pix, e, l, most)
	} else if e.across == 1 {
		chromaBetweenColumns(&pix[e.at], e.along, l)
	} else {
		chromaBetweenRows(&pix[e.at], e.across, l)
	}
}
