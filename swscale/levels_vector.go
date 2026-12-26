// Vector code for the conversion of YUV to RGB
// Copyright (C) 2001-2012 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libswscale/output.c in FFmpeg 9.1.

//go:build goexperiment.simd && (amd64 || arm64)

package swscale

import (
	_ "simd/archsimd" // The compiler can then inline the methods of the vectors.
	"unsafe"

	"github.com/avsuite-go/ffmpeg/internal/vec"
)

func init() {
	levelBytes.Add(vec.NameAVX2, levelBytesAVX2, vec.HasAVX2())
	levelValues.Add(vec.NameAVX2, levelValuesAVX2, vec.HasAVX2())
}

// levelVectors is a [levelFormula] in vectors.
type levelVectors struct {
	start, scale, zero, largest  vec.Int32x8
	red, greenU, greenV, blue    [2]vec.Int32x8 // The base and the scale.
	redAt, greenAt, blueAt, high vec.Uint32x8
	unused                       vec.Int32x8
	order                        vec.Int8x32 // Moves four pixels with 24 bits together.
	size                         int
}

// packedPixels has the order of the bytes that removes the fourth byte of each pixel.
var packedPixels = [32]int8{
	0, 1, 2, 4, 5, 6, 8, 9, 10, 12, 13, 14, -1, -1, -1, -1, 0, 1, 2, 4, 5, 6, 8, 9, 10, 12, 13, 14, -1, -1, -1, -1,
}

// set fills the vectors.
//
// Parameters:
//   - l: the formula.
func (t *levelVectors) set(l *levelFormula) {
	wide, bits := vec.BroadcastInt32x8, vec.BroadcastUint32x8
	pair := func(c vectorChroma) [2]vec.Int32x8 { return [2]vec.Int32x8{wide(c.base), wide(c.scale)} }
	t.start, t.scale, t.zero, t.largest = wide(l.start), wide(l.scale), wide(0), wide(255)
	t.red, t.greenU, t.greenV, t.blue = pair(l.red), pair(l.greenU), pair(l.greenV), pair(l.blue)
	t.redAt, t.greenAt, t.blueAt, t.high = bits(l.redAt), bits(l.greenAt), bits(l.blueAt), bits(16)
	t.unused, t.order, t.size = wide(int32(l.unused)), vec.LoadInt8x32Array(&packedPixels), l.size
}

// offset returns the offset for chroma values.
//
// Parameters:
//   - f: the formula.
//   - chroma: the values.
func (t *levelVectors) offset(f *[2]vec.Int32x8, chroma vec.Int32x8) vec.Int32x8 {
	return chroma.Mul(f[1]).ShiftRight(t.high).Add(f[0])
}

// level returns the levels for indexes.
//
// Parameters:
//   - index: the indexes.
func (t *levelVectors) level(index vec.Int32x8) vec.Int32x8 {
	return index.Mul(t.scale).Add(t.start).ShiftRight(t.high).Max(t.zero).Min(t.largest)
}

// write writes eight pixels. If the pixels have 24 bits, the function writes four more bytes.
//
// Parameters:
//   - to: the output.
//   - y, u, v: the values for each pixel. The chroma must be from 0 to 255.
func (t *levelVectors) write(to unsafe.Pointer, y, u, v vec.Int32x8) {
	red := t.level(t.offset(&t.red, v).Add(y)).ShiftLeft(t.redAt)
	green := t.level(t.offset(&t.greenU, u).Add(t.offset(&t.greenV, v)).Add(y)).ShiftLeft(t.greenAt)
	blue := t.level(t.offset(&t.blue, u).Add(y)).ShiftLeft(t.blueAt)
	pixels := red.Or(green).Or(blue).Or(t.unused).ToBits().AsUint8x32()
	if t.size == 4 {
		pixels.StoreArray((*[32]uint8)(to))
		return
	}
	pixels = pixels.PermuteOrZeroGrouped(t.order)
	pixels.GetLo().StoreArray((*[16]uint8)(to))
	pixels.GetHi().StoreArray((*[16]uint8)(unsafe.Add(to, 12)))
}

// groups returns the number of pixels that a function with vectors can write. It is a multiple of eight.
//
// Parameters:
//   - dst: the output.
//   - width: the number of pixels.
//   - u, v: the number of chroma values.
func (t *levelVectors) groups(dst []byte, width, u, v int) int {
	width = min(width, 2*u, 2*v, len(dst)/t.size)
	if t.size == 3 { // The last group writes four more bytes.
		width = min(width, (len(dst)-4)/3)
	}
	return max(width, 0) &^ 7
}

// twice repeats each byte, for the chroma of two pixels.
var twice = [16]int8{0, 0, 1, 1, 2, 2, 3, 3, -1, -1, -1, -1, -1, -1, -1, -1}

// levelBytesAVX2 is [levelsPlain] with vectors.
//
// Parameters: refer to [levelRow].
func levelBytesAVX2(dst []byte, y, u, v []uint8, c *yuvToRGB) {
	var t levelVectors
	t.set(c.formula)
	order := vec.LoadInt8x16Array(&twice)
	chroma := func(p *uint8) vec.Int32x8 {
		four := vec.BroadcastUint32x4(*(*uint32)(unsafe.Pointer(p))).AsUint8x16()
		return four.PermuteOrZero(order).ExtendLo8ToUint32().BitsToInt32()
	}
	width := t.groups(dst, len(y), len(u), len(v))
	for x := 0; x < width; x += 8 {
		luma := vec.BroadcastUint64x2(*(*uint64)(unsafe.Pointer(&y[x]))).AsUint8x16().ExtendLo8ToUint32().BitsToInt32()
		t.write(unsafe.Pointer(&dst[x*t.size]), luma, chroma(&u[x/2]), chroma(&v[x/2]))
	}
	vec.ClearUpperHalves()
	levelsPlain(dst[width*t.size:], y[width:], u[width/2:], v[width/2:], c)
}

// levelValuesAVX2 is [levelsPlain] with vectors.
//
// Parameters: refer to [levelRow].
func levelValuesAVX2(dst []byte, y, u, v []int32, c *yuvToRGB) {
	var t levelVectors
	t.set(c.formula)
	chroma := func(p *int32) vec.Int32x8 {
		four := vec.LoadInt32x4Array((*[4]int32)(unsafe.Pointer(p)))
		return t.zero.SetLo(four.InterleaveLo(four)).SetHi(four.InterleaveHi(four)).Max(t.zero).Min(t.largest)
	}
	width := t.groups(dst, len(y), len(u), len(v))
	for x := 0; x < width; x += 8 {
		luma := vec.LoadInt32x8Array((*[8]int32)(y[x:]))
		t.write(unsafe.Pointer(&dst[x*t.size]), luma, chroma(&u[x/2]), chroma(&v[x/2]))
	}
	vec.ClearUpperHalves()
	levelsPlain(dst[width*t.size:], y[width:], u[width/2:], v[width/2:], c)
}
