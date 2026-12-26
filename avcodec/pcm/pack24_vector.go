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

//go:build goexperiment.simd && (amd64 || arm64)

package pcm

import (
	_ "simd/archsimd" // The compiler can then inline the methods of the vectors.

	"github.com/avsuite-go/ffmpeg/internal/vec"
)

// The portable vector package cannot move bytes between samples, so this file uses the package for AMD64.

func init() {
	supported := vec.HasAVX()
	const no = -1 // Put a zero here.
	add := func(order byteOrder, unpack, pack [16]int8) {
		tables := pack24[order]
		plainUnpack, plainPack := tables.unpack.Best, tables.pack.Best
		tables.unpack.Add(vec.NameAVX, func(dst, src []byte, mask uint32) { unpackAVX(dst, src, mask, &unpack, plainUnpack) }, supported)
		tables.pack.Add(vec.NameAVX, func(dst, src []byte, mask uint32) { packAVX(dst, src, mask, &pack, plainPack) }, supported)
	}
	// Each table gives the position of the source byte for each byte of the result.
	add(little,
		[16]int8{no, 0, 1, 2, no, 3, 4, 5, no, 6, 7, 8, no, 9, 10, 11},
		[16]int8{1, 2, 3, 5, 6, 7, 9, 10, 11, 13, 14, 15, no, no, no, no})
	add(big,
		[16]int8{no, 2, 1, 0, no, 5, 4, 3, no, 8, 7, 6, no, 11, 10, 9},
		[16]int8{3, 2, 1, 7, 6, 5, 11, 10, 9, 15, 14, 13, no, no, no, no})
}

// unpackAVX decodes 4 samples in each step.
//
// Parameters:
//   - dst, src, mask: refer to [resize24].
//   - positions: the positions of the bytes.
//   - plain: the function for the last samples.
func unpackAVX(dst, src []byte, mask uint32, positions *[16]int8, plain resize24) {
	order, masks := vec.LoadInt8x16Array(positions), vec.BroadcastUint32x4(mask).ReshapeToUint8s()
	for len(src) >= 16 && len(dst) >= 16 {
		vec.LoadUint8x16(src).PermuteOrZero(order).Xor(masks).Store(dst)
		dst, src = dst[16:], src[12:]
	}
	plain(dst, src, mask)
}

// packAVX encodes 4 samples in each step. It writes 4 bytes too many, and the next step replaces them.
//
// Parameters: refer to [unpackAVX].
func packAVX(dst, src []byte, mask uint32, positions *[16]int8, plain resize24) {
	order, masks := vec.LoadInt8x16Array(positions), vec.BroadcastUint32x4(mask).ReshapeToUint8s()
	for len(src) >= 16 && len(dst) >= 16 {
		vec.LoadUint8x16(src).Xor(masks).PermuteOrZero(order).Store(dst)
		dst, src = dst[12:], src[16:]
	}
	plain(dst, src, mask)
}
