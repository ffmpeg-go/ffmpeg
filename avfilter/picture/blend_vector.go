// blending of two pictures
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

// Ported to Go from libavfilter/x86/vf_overlay.asm in FFmpeg 9.1.

//go:build goexperiment.simd && (amd64 || arm64)

package picture

import (
	_ "simd/archsimd" // The compiler can then inline the methods of the vectors.

	"github.com/avsuite-go/ffmpeg/internal/vec"
)

func init() { blendBytes.Add(vec.NameAVX2, blendBytesAVX2, vec.HasAVX2()) }

// blendBytesAVX2 is [blendBytesPlain] with vectors.
//
// Parameters: refer to blendBytesPlain.
func blendBytesAVX2(dst, src, alphas []uint8) {
	low := vec.BroadcastUint16x16(255)
	half, factor := vec.BroadcastUint16x16(128), vec.BroadcastUint16x16(257)
	blend := func(old, color, alpha vec.Uint16x16) vec.Uint16x16 {
		return old.Mul(low.Sub(alpha)).Add(color.Mul(alpha)).Add(half).MulHigh(factor)
	}
	for len(dst) >= 32 && len(src) >= 32 && len(alphas) >= 32 {
		d := vec.LoadUint8x32(dst).ReshapeToUint16s()
		s := vec.LoadUint8x32(src).ReshapeToUint16s()
		a := vec.LoadUint8x32(alphas).ReshapeToUint16s()
		// The bytes with an even index and the bytes with an odd index are in different vectors.
		even := blend(d.And(low), s.And(low), a.And(low))
		odd := blend(d.ShiftAllRight(8), s.ShiftAllRight(8), a.ShiftAllRight(8))
		even.Or(odd.ShiftAllLeft(8)).ReshapeToUint8s().Store(dst)
		dst, src, alphas = dst[32:], src[32:], alphas[32:]
	}
	vec.ClearUpperHalves()
	blendBytesPlain(dst, src, alphas)
}
