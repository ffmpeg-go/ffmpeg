// Assembly code for the HEVC decoder
// Copyright (C) 2012 - 2013 Guillaume Martres
// Copyright (C) 2012 - 2013 Mickael Raulet
// Copyright (C) 2012 - 2013 Gildas Cocherel
// Copyright (C) 2012 - 2013 Wassim Hamidouche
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

package hevc

import (
	"unsafe"

	"github.com/avsuite-go/ffmpeg/internal/mocomp"
	"github.com/avsuite-go/ffmpeg/internal/vec"
)

// addAssembly adds the assembly code to the tables of functions.
func addAssembly() {
	bytes, words := byteKernels.Best, wordKernels.Best
	bytes.interpolate, words.interpolate = interpolateAsm[uint8], interpolateAsm[uint16]
	bytes.round, words.round = roundAsm[uint8], roundAsm[uint16]
	bytes.average, words.average = averageAsm[uint8], averageAsm[uint16]
	byteKernels.Add("asm", bytes, vec.HasAVX2())
	wordKernels.Add("asm", words, vec.HasAVX2())
}

// vectorKernelsOf returns the functions with vector code. The assembly code uses them for sizes that it does not support.
func vectorKernelsOf[P sample]() *kernels[P] {
	if k, ok := any(&byteVectors).(*kernels[P]); ok {
		return k
	}
	return any(&wordVectors).(*kernels[P])
}

// interpolateAsm is an [interpolateFunc] with assembly.
//
// Parameters: refer to interpolateFunc.
func interpolateAsm[P sample](dst *predicted, src area[P], width, height int, filterX, filterY *[8]int8, depth uint, rows *filteredRows) {
	var isDone bool
	if unsafe.Sizeof(P(0)) == 1 {
		pix := unsafe.Slice((*uint8)(unsafe.Pointer(unsafe.SliceData(src.pix))), len(src.pix))
		isDone = applyFilters(dst, pix, src.stride, width, height, filterX, filterY, depth, rows)
	} else {
		pix := unsafe.Slice((*int16)(unsafe.Pointer(unsafe.SliceData(src.pix))), len(src.pix))
		isDone = applyFilters(dst, pix, src.stride, width, height, filterX, filterY, depth, rows)
	}
	if !isDone {
		vectorKernelsOf[P]().interpolate(dst, src, width, height, filterX, filterY, depth, rows)
	}
}

// applyFilters filters a block. It returns false if there is no filter, or if the assembly code does not support the block.
//
// Parameters:
//   - src, stride: the samples and the distance between two rows.
//   - dst, width, height, filterX, filterY, depth, rows: refer to [interpolateFunc].
func applyFilters[P uint8 | int16](dst *predicted, src []P, stride, width, height int, filterX, filterY *[8]int8, depth uint, rows *filteredRows) bool {
	b := mocomp.Block[P]{Dst: dst[:], DstStride: partStride, SrcStride: stride, Step: 1, Width: width, Height: height}
	switch {
	case filterX == nil && filterY == nil:
		return false
	case filterY == nil:
		b.Src = src[marginBefore*stride:]
		f := mocomp.NewFilter(filterX, 0, depth-8)
		return mocomp.Apply(&b, &f)
	case filterX == nil:
		b.Src, b.Step = src[marginBefore:], stride
		f := mocomp.NewFilter(filterY, 0, depth-8)
		return mocomp.Apply(&b, &f)
	}
	b.Dst, b.Src, b.Height = rows[:], src, height+marginBefore+marginAfter
	across, down := mocomp.NewFilter(filterX, 0, depth-8), mocomp.NewFilter(filterY, 0, 6)
	return mocomp.Apply(&b, &across) && mocomp.Apply(&mocomp.Block[int16]{
		Dst: dst[:], DstStride: partStride, Src: rows[:], SrcStride: partStride, Step: partStride, Width: width, Height: height,
	}, &down)
}

// noPrediction is a prediction without an effect on an average.
var noPrediction predicted

// roundAsm is [roundBlock] with assembly.
//
// Parameters: refer to roundBlock.
func roundAsm[P sample](dst area[P], src *predicted, width, height int, shift uint, most int32) {
	if !addPredictions(dst, src, &noPrediction, width, height, shift, most) {
		vectorKernelsOf[P]().round(dst, src, width, height, shift, most)
	}
}

// averageAsm is [averageBlocks] with assembly.
//
// Parameters: refer to averageBlocks.
func averageAsm[P sample](dst area[P], a, b *predicted, width, height int, shift uint, most int32) {
	if !addPredictions(dst, a, b, width, height, shift, most) {
		vectorKernelsOf[P]().average(dst, a, b, width, height, shift, most)
	}
}

// addPredictions calculates the sum of two predictions and rounds it. It returns false if the assembly code does not support the size.
//
// Parameters: refer to [averageBlocks].
func addPredictions[P sample](dst area[P], a, b *predicted, width, height int, shift uint, most int32) bool {
	return mocomp.Average(&mocomp.Pair[P]{
		Dst: dst.pix, DstStride: dst.stride, First: a[:], Second: b[:], Stride: partStride, Width: width, Height: height,
		Round: 1 << shift >> 1, Shift: shift, Most: most,
	})
}
