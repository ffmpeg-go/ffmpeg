// dav1d, functions for programs without assembly code
// Copyright © 2018, VideoLAN and dav1d authors
// Copyright © 2018, Two Orioles, LLC
// The file COPYING has the licence.

//go:build goexperiment.simd && (arm64 || (amd64 && !ffasm))

package dav1d

import "github.com/avsuite-go/ffmpeg/internal/mocomp"

// addAssembly does nothing, because the program has no assembly code.
func addAssembly() {}

// bestFilterBytes is the fastest version of [filterBytes].
//
// Parameters: refer to filterBytes.
func bestFilterBytes(dst []int16, stride int, src []uint8, from, step, width, height int, f *mocomp.Filter) {
	filterBytes(dst, stride, src, from, step, width, height, f)
}

// bestFilterWords is the fastest version of [filterWords].
//
// Parameters: refer to filterBytes.
func bestFilterWords(dst []int16, stride int, src []int16, from, step, width, height int, f *mocomp.Filter) {
	filterWords(dst, stride, src, from, step, width, height, f)
}

// bestStoreRows is the fastest version of [storeRows].
//
// Parameters: refer to storeRows.
func bestStoreRows[P sample](dst []P, stride int, src []int16, from, width, height int, most int32) {
	storeRows(dst, stride, src, from, width, height, most)
}
