//go:build goexperiment.simd && (amd64 || arm64)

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

package tx

import (
	"unsafe"

	"github.com/avsuite-go/ffmpeg/internal/vec"
)

func init() {
	supported := vec.HasAVX2()
	floatTables.kernels.fft.Add(vec.NameAVX2, floatFFTAVX2, supported)
	floatTables.kernels.rotate.Add(vec.NameAVX2, floatRotateAVX2, supported)
	floatTables.kernels.unfold.Add(vec.NameAVX2, floatUnfoldAVX2, supported)
	floatTables.kernels.separate.Add(vec.NameAVX2, floatSeparateAVX2, supported)
	floatTables.kernels.addProducts.Add(vec.NameAVX2, floatAddProductsAVX2, supported)
	fixedTables.kernels.fft.Add(vec.NameAVX2, fixedFFTAVX2, supported)
	fixedTables.kernels.rotate.Add(vec.NameAVX2, fixedRotateAVX2, supported)
	fixedTables.kernels.unfold.Add(vec.NameAVX2, fixedUnfoldAVX2, supported)
}

// A vector has eight real numbers, which are four complex numbers. These are the orders for permutations of a vector.
var (
	// factorOrder makes complex numbers from the four numbers of a table at i, and the four numbers that end at n-i.
	factorOrder = [8]uint32{0, 7, 1, 6, 2, 5, 3, 4}
	// reverseOrder puts the last complex number first.
	reverseOrder = [8]uint32{6, 7, 4, 5, 2, 3, 0, 1}
	// pairOrder makes complex numbers from four real parts and four imaginary parts.
	pairOrder = [8]uint32{0, 4, 1, 5, 2, 6, 3, 7}
	// swapHighOrder exchanges the real and the imaginary parts of the last two complex numbers.
	swapHighOrder = [8]uint32{0, 1, 2, 3, 5, 4, 7, 6}
)

// These masks select the first element, and the numbers in an even or an odd position.
var (
	realParts = [8]int32{-1, 0, -1, 0, -1, 0, -1, 0}
	// noFactor selects the numbers of a short transform that have the factor 1.
	noFactor = [8]int32{-1, -1, 0, 0, -1, -1, 0, 0}
	// firstOnly selects the first complex number.
	firstOnly = [8]int32{-1, -1, 0, 0, 0, 0, 0, 0}
)

// load4 returns the address of four complex numbers for the load and store functions.
//
// Parameters:
//   - s: the numbers.
//   - i: the index of the first number.
func load4[T Sample](s []Complex[T], i int) *[8]T {
	return (*[8]T)(unsafe.Pointer((*[4]Complex[T])(s[i:])))
}

// loadMask returns a mask for a vector.
//
// Parameters:
//   - mask: the elements, which are -1 for true.
func loadMask(mask *[8]int32) vec.Mask32x8 {
	return vec.LoadInt32x8Array(mask).Less(vec.Int32x8{})
}
