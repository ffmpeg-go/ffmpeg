// Blocks that move by eighths of a pixel, with vectors
// Copyright (c) 2006 Konstantin Shishkov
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

// Ported to Go from libavcodec/vc1dsp.c in FFmpeg 9.1.

//go:build goexperiment.simd && (amd64 || arm64)

package blocks

import (
	"github.com/avsuite-go/ffmpeg/internal/pixels"
	"github.com/avsuite-go/ffmpeg/internal/vec"
)

func init() {
	for average := range EighthPels {
		EighthPels[average][0].Add(vec.NameAVX2, func(dst, src []byte, stride, x, y, round int) {
			moveEighthsAVX2(dst, src, stride, x, y, round, average != 0)
		}, vec.HasAVX2())
		EighthPels[average][1].Add(vec.NameAVX2, func(dst, src []byte, stride, x, y, round int) {
			moveFourEighthsAVX2(dst, src, stride, x, y, round, average != 0)
		}, vec.HasAVX2())
	}
}

// moveEighthsAVX2 is [moveEighths] with vectors, for 8 columns. It calculates two rows at the same time.
//
// Parameters: refer to moveEighths.
func moveEighthsAVX2(dst, src []byte, stride, x, y, round int, average bool) {
	const size = 8
	out, in := pixels.NewView(dst, stride, size, size), pixels.NewView(src, stride, size+1, size+1)
	factor := func(v int) vec.Uint16x16 { return vec.BroadcastUint16x16(uint16(v)) }
	load := func(at int) vec.Uint16x16 { return in.LoadPair8(at, at+stride).ExtendToUint16() }
	a, b, c, d, add := factor((8-x)*(8-y)), factor(x*(8-y)), factor((8-x)*y), factor(x*y), factor(round)
	for row := 0; row < size; row += 2 {
		at := row * stride
		sum := load(at).Mul(a).Add(load(at + 1).Mul(b)).Add(load(at + stride).Mul(c)).Add(load(at + stride + 1).Mul(d))
		result := pixels.ToBytes(sum.Add(add).ShiftAllRight(6))
		if average {
			result = result.Average(out.LoadPair8(at, at+stride))
		}
		out.StorePair8(at, at+stride, result)
	}
	vec.ClearUpperHalves()
}

// moveFourEighthsAVX2 is moveEighths with vectors, for 4 columns.
//
// Parameters: refer to moveEighths.
func moveFourEighthsAVX2(dst, src []byte, stride, x, y, round int, average bool) {
	const size = 4
	pixels.PrepareSmallVectors()
	out, in := pixels.NewView(dst, stride, size, size), pixels.NewView(src, stride, size+1, size+1)
	factor := func(v int) vec.Uint16x8 { return vec.BroadcastUint16x8(uint16(v)) }
	load := func(at int) vec.Uint16x8 { return in.Load4(at).ExtendLo8ToUint16() }
	a, b, c, d, add := factor((8-x)*(8-y)), factor(x*(8-y)), factor((8-x)*y), factor(x*y), factor(round)
	for row := range size {
		at := row * stride
		sum := load(at).Mul(a).Add(load(at + 1).Mul(b)).Add(load(at + stride).Mul(c)).Add(load(at + stride + 1).Mul(d))
		result := sum.Add(add).ShiftAllRight(6).AsUint8x16().PermuteOrZero(vec.LoadInt8x16Array(&pixels.LowBytes))
		if average {
			result = result.Average(out.Load4(at))
		}
		out.Store4(at, result)
	}
}
