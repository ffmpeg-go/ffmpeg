// dav1d, assembly code
// Copyright © 2018, VideoLAN and dav1d authors
// Copyright © 2018, Two Orioles, LLC
// The file COPYING has the licence.

//go:build ffasm && goexperiment.simd

package dav1d

import (
	"unsafe"

	"github.com/avsuite-go/ffmpeg/internal/mocomp"
	"github.com/avsuite-go/ffmpeg/internal/vec"
)

// addAssembly adds the assembly code to the tables of functions.
func addAssembly() {
	bytes, words := byteKernels.Best, wordKernels.Best
	bytes.filterAlong, words.filterAlong = filterAlongBlock[uint8], filterAlongBlock[uint16]
	bytes.average, words.average = averageBlock[uint8], averageBlock[uint16]
	byteKernels.Add("asm", bytes, vec.HasAVX2())
	wordKernels.Add("asm", words, vec.HasAVX2())
}

// filterAlongAsm is [filterAlong] in assembly. All distances are in bytes.
//
// Parameters:
//   - dst, stride: the output.
//   - src, from: the block in the strip.
//   - taps, count: the taps.
//   - width, height: the size of the block.
//   - size: the number of bytes in a sample of the output.
//
//go:noescape
func filterAlongAsm(dst unsafe.Pointer, stride int, src *int16, from int, taps *alongTap, count, width, height, size int)

// averageBlock is [average] with assembly for the usual weight.
//
// Parameters: refer to average.
func averageBlock[P sample](m *mixture[P], weight int32) {
	extra := middleBits(m.most)
	if weight != 8 || !mocomp.Average(&mocomp.Pair[P]{
		Dst: m.dst, DstStride: m.stride, First: m.first, Second: m.second, Stride: m.width, Width: m.width, Height: m.height,
		Round: int16(1<<extra + middleBias(m.most)*2), Shift: extra + 1, Most: m.most,
	}) {
		averageAVX2(m, weight)
	}
}

// applyFilter filters a block with assembly. It returns false if a list is too short for the assembly code.
//
// Parameters: refer to [filterBytes].
func applyFilter[P uint8 | int16](dst []int16, stride int, src []P, from, step, width, height int, f *mocomp.Filter) bool {
	return mocomp.Apply(&mocomp.Block[P]{
		Dst: dst, DstStride: stride, Src: src, SrcStride: from, Step: step, Width: width, Height: height,
	}, f)
}

// bestFilterBytes is the fastest version of [filterBytes].
//
// Parameters: refer to filterBytes.
func bestFilterBytes(dst []int16, stride int, src []uint8, from, step, width, height int, f *mocomp.Filter) {
	if !applyFilter(dst, stride, src, from, step, width, height, f) {
		filterBytes(dst, stride, src, from, step, width, height, f)
	}
}

// bestFilterWords is the fastest version of [filterWords].
//
// Parameters: refer to filterBytes.
func bestFilterWords(dst []int16, stride int, src []int16, from, step, width, height int, f *mocomp.Filter) {
	if !applyFilter(dst, stride, src, from, step, width, height, f) {
		filterWords(dst, stride, src, from, step, width, height, f)
	}
}

// bestStoreRows is the fastest version of [storeRows].
//
// Parameters: refer to storeRows.
func bestStoreRows[P sample](dst []P, stride int, src []int16, from, width, height int, most int32) {
	if !isByte[P]() || !mocomp.StoreBytes(sameMemory[uint8](dst), stride, src, from, width, height) {
		storeRows(dst, stride, src, from, width, height, most)
	}
}

// filterAlongBlock is [filterAlong] with assembly.
//
// Parameters: refer to filterAlong.
func filterAlongBlock[P sample](b *directionalBlock[P]) {
	var list [12]alongTap
	taps := b.alongTaps(&list)
	if len(taps) == 0 {
		filterAlongAVX2(b)
		return
	}
	size := int(unsafe.Sizeof(P(0)))
	for i := range taps {
		taps[i].step *= 2
	}
	// The strip has 2 more rows and columns on each side of the block. A row has space for a complete vector.
	_, _ = b.src[b.start-2*b.sourceStride-2], b.src[b.start+(b.height+1)*b.sourceStride+2+8-1]
	_ = b.dst[(b.height-1)*b.stride+b.width-1]
	filterAlongAsm(unsafe.Pointer(&b.dst[0]), b.stride*size, &b.src[b.start], 2*b.sourceStride, &taps[0], len(taps), b.width, b.height, size)
}
