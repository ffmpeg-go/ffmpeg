// Copyright (c) 2002-2014 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libavcodec/lossless_videodsp.c and libavcodec/huffyuvdsp.c in FFmpeg 9.1.

// Package losslessvideo contains the parts that are common to lossless video codecs: the predictions of a row and the Huffman codes.
package losslessvideo

import (
	"encoding/binary"
	"unsafe"

	"github.com/avsuite-go/ffmpeg/avutil"
)

// Sample is the type of a sample in a plane.
type Sample interface{ uint8 | uint16 }

// AddLeft adds each sample to the result for the sample before it. It returns the last result.
//
// Parameters:
//   - dst: gets the results.
//   - src: the differences. It can be the same memory as dst.
//   - left: the result before the first sample.
//   - mask: the bits that a result can have.
func AddLeft[T Sample](dst, src []T, left, mask T) T {
	dst = dst[:len(src)]
	for i, v := range src {
		left = (left + v) & mask
		dst[i] = left
	}
	return left
}

// AddRow adds the samples of a different row to a row.
//
// Parameters:
//   - dst: the row.
//   - src: the different row. It has at least as many samples.
//   - mask: the bits that a result can have.
func AddRow[T Sample](dst, src []T, mask T) { addRow(dst, src, mask, 0) }

// AddCenteredRow is [AddRow] for differences with the middle of the range as their zero.
//
// Parameters: refer to [AddRow].
func AddCenteredRow[T Sample](dst, src []T, mask T) { addRow(dst, src, mask, mask^mask>>1) }

// addRow adds a row and changes one bit of each result. It adds as many samples as fit in 8 bytes at a time.
//
// Parameters:
//   - dst, src, mask: refer to [AddRow].
//   - flip: the bit that changes, or zero. For the highest bit, this is equal to a subtraction of the middle of the range.
func addRow[T Sample](dst, src []T, mask, flip T) {
	const step = 8
	size := int(unsafe.Sizeof(mask))
	a, b := avutil.Bytes(dst), avutil.Bytes(src[:len(dst)])
	ones := ^uint64(0) / uint64(^T(0)) // The value 1 for each sample.
	low := ones * uint64(mask>>1)
	high := ones*uint64(mask) - low
	flips := ones * uint64(flip)
	for i := 0; i+step <= len(a); i += step {
		sum := addPacked(binary.LittleEndian.Uint64(a[i:]), binary.LittleEndian.Uint64(b[i:]), low, high)
		binary.LittleEndian.PutUint64(a[i:], sum^flips)
	}
	for i := len(a) &^ (step - 1) / size; i < len(dst); i++ {
		dst[i] = (dst[i]+src[i])&mask ^ flip
	}
}

// addPacked adds the pairs of samples in two numbers. A carry does not go to the next sample.
//
// Parameters:
//   - a, b: the samples.
//   - low: the bits of the samples without the highest bit of each sample.
//   - high: the highest bit of each sample.
func addPacked(a, b, low, high uint64) uint64 { return (a&low + b&low) ^ (a^b)&high }

// AddGradient adds the sample above and the left sample to each sample, and subtracts the sample to the left above.
// It returns the last value of the sum in left.
//
// Parameters:
//   - dst: gets the results.
//   - above: the row above.
//   - src: the differences. It can be the same memory as dst.
//   - left: the sample to the left of the row minus the sample above it. Zero for a row without samples to the left.
//   - mask: the bits that a result can have.
func AddGradient[T Sample](dst, above, src []T, left, mask T) T {
	dst, above = dst[:len(src)], above[:len(src)]
	for i, v := range src {
		left += v
		dst[i] = (above[i] + left) & mask
	}
	return left & mask
}

// AddPixels is [AddLeft] for pixels with four bytes. It returns the last result.
//
// Parameters:
//   - dst: gets the results.
//   - src: the differences. It can be the same memory as dst.
//   - left: the result before the first pixel.
func AddPixels(dst, src []byte, left uint32) uint32 {
	const (
		step = 4
		low  = 0x7f7f7f7f
		high = 0x80808080
	)
	for ; len(src) >= step; dst, src = dst[step:], src[step:] {
		left = uint32(addPacked(uint64(left), uint64(binary.LittleEndian.Uint32(src)), low, high))
		binary.LittleEndian.PutUint32(dst, left)
	}
	return left
}

// Neighbors has the samples to the left of the next sample.
type Neighbors[T Sample] struct {
	Left   T // The last result.
	Corner T // The sample above it.
}

// AddMedian adds the median of the left sample, the sample above and their gradient to the samples of a row.
//
// Parameters:
//   - dst: gets the results.
//   - above: the row above.
//   - src: the differences. It can be the same memory as dst.
//   - n: the samples to the left of the row. The function changes them to the last ones of the row.
//   - mask: the bits that a result can have.
//   - wrap: the bits that the gradient can have. If it is -1, the gradient can be negative or more than the largest sample.
func AddMedian[T Sample](dst, above, src []T, n *Neighbors[T], mask T, wrap int) {
	dst, above = dst[:len(src)], above[:len(src)]
	left, corner := int(n.Left), int(n.Corner)
	for i, v := range src {
		top := int(above[i])
		gradient := (left + top - corner) & wrap
		left = (max(min(left, top), min(max(left, top), gradient)) + int(v)) & int(mask)
		corner = top
		dst[i] = T(left)
	}
	n.Left, n.Corner = T(left), T(corner)
}
