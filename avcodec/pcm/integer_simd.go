// PCM codecs
// Copyright (c) 2001 Fabrice Bellard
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

package pcm

import (
	"simd"

	"github.com/avsuite-go/ffmpeg/internal/kernel"
)

func init() {
	hardware := !simd.Emulated()
	keep.Add("vector", keepVector, hardware)
	swap16.Add("vector", swap16Vector, hardware)
	swap32.Add("vector", swap32Vector, hardware)
	swap64.Add("vector", swap64Vector, hardware)
}

// The vector functions rotate the parts of each sample until all bytes are in the opposite order.

// keepVector is [keepPlain] with vectors.
//
// Parameters: refer to [reorder].
func keepVector(dst, src []byte, mask uint64) {
	masks := simd.BroadcastUint64s(mask).ReshapeToUint8s()
	width := masks.Len()
	for len(src) >= width && len(dst) >= width {
		simd.LoadUint8s(src).Xor(masks).Store(dst)
		dst, src = dst[width:], src[width:]
	}
	kernel.FinishVectors()
	keepPlain(dst, src, mask)
}

// swap16Vector is [swap16Plain] with vectors.
//
// Parameters: refer to [reorder].
func swap16Vector(dst, src []byte, mask uint64) {
	masks := simd.BroadcastUint64s(mask).ReshapeToUint8s()
	width := masks.Len()
	for len(src) >= width && len(dst) >= width {
		v := simd.LoadUint8s(src).ReshapeToUint16s().RotateAllLeft(8)
		v.ReshapeToUint8s().Xor(masks).Store(dst)
		dst, src = dst[width:], src[width:]
	}
	kernel.FinishVectors()
	swap16Plain(dst, src, mask)
}

// swap32Vector is the version for 32-bit samples.
//
// Parameters: refer to [reorder].
func swap32Vector(dst, src []byte, mask uint64) {
	masks := simd.BroadcastUint64s(mask).ReshapeToUint8s()
	width := masks.Len()
	for len(src) >= width && len(dst) >= width {
		v := simd.LoadUint8s(src).ReshapeToUint32s().RotateAllLeft(16).ReshapeToUint16s().RotateAllLeft(8)
		v.ReshapeToUint8s().Xor(masks).Store(dst)
		dst, src = dst[width:], src[width:]
	}
	kernel.FinishVectors()
	swapPlain(dst, src, mask, 32)
}

// swap64Vector is the version for 64-bit samples.
//
// Parameters: refer to [reorder].
func swap64Vector(dst, src []byte, mask uint64) {
	masks := simd.BroadcastUint64s(mask).ReshapeToUint8s()
	width := masks.Len()
	for len(src) >= width && len(dst) >= width {
		v := simd.LoadUint8s(src).ReshapeToUint64s().RotateAllLeft(32).ReshapeToUint32s().
			RotateAllLeft(16).ReshapeToUint16s().RotateAllLeft(8)
		v.ReshapeToUint8s().Xor(masks).Store(dst)
		dst, src = dst[width:], src[width:]
	}
	kernel.FinishVectors()
	swapPlain(dst, src, mask, 0)
}
