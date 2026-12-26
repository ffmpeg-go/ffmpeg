// Rows of samples for vector code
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

package pixels

import (
	"simd/archsimd"
	"unsafe"
)

// PrepareSmallVectors clears the upper halves of all vectors. Call it at the start of a function that uses only 128-bit
// vectors. The compiler mixes the two types of vector instructions in such a function, and the runtime can leave data in the
// upper halves when it stops a goroutine. On some processors, each change of the type then needs approximately 50 ns.
func PrepareSmallVectors() { archsimd.ClearAVXUpperBits() }

// View reads and writes the samples of a block. [NewView] examines the size of the block one time. The other methods do not
// examine their parameters, thus they are much faster than slices. The caller must keep to the size.
//
// The parameter at of all methods is the distance from the first sample of the block.
type View struct{ start unsafe.Pointer }

// NewView makes a view. It panics if the samples do not contain the full block.
//
// Parameters:
//   - pix: the samples, from the first one of the block.
//   - stride: the distance between two rows. It must not be negative.
//   - width: the number of samples from the start of a row to the end of the last vector.
//   - height: the number of rows. It must be more than zero.
func NewView(pix []uint8, stride, width, height int) View {
	if stride < 0 || width <= 0 || height <= 0 || len(pix) < (height-1)*stride+width {
		panic("pixels: the block is larger than its samples")
	}
	return View{unsafe.Pointer(&pix[0])}
}

// Load32 reads 32 samples.
func (v View) Load32(at int) archsimd.Uint8x32 {
	return archsimd.LoadUint8x32Array((*[32]uint8)(unsafe.Add(v.start, at)))
}

// Load16 reads 16 samples.
func (v View) Load16(at int) archsimd.Uint8x16 {
	return archsimd.LoadUint8x16Array((*[16]uint8)(unsafe.Add(v.start, at)))
}

// Load8 reads 8 samples. The other bytes are zero.
func (v View) Load8(at int) archsimd.Uint8x16 {
	return archsimd.BroadcastUint64x2(0).SetElem(0, *(*uint64)(unsafe.Add(v.start, at))).AsUint8x16()
}

// Load4 reads 4 samples. The other bytes are zero.
func (v View) Load4(at int) archsimd.Uint8x16 {
	return archsimd.BroadcastUint32x4(0).SetElem(0, *(*uint32)(unsafe.Add(v.start, at))).AsUint8x16()
}

// LoadPair8 reads two groups of 8 samples.
//
// Parameters:
//   - first, second: the distances of the groups from the first sample.
func (v View) LoadPair8(first, second int) archsimd.Uint8x16 {
	return v.Load8(first).AsUint64x2().SetElem(1, *(*uint64)(unsafe.Add(v.start, second))).AsUint8x16()
}

// Store32 writes 32 samples.
func (v View) Store32(at int, s archsimd.Uint8x32) {
	s.StoreArray((*[32]uint8)(unsafe.Add(v.start, at)))
}

// Store16 writes 16 samples.
func (v View) Store16(at int, s archsimd.Uint8x16) {
	s.StoreArray((*[16]uint8)(unsafe.Add(v.start, at)))
}

// Store8 writes the first 8 samples of a vector.
func (v View) Store8(at int, s archsimd.Uint8x16) {
	*(*uint64)(unsafe.Add(v.start, at)) = s.AsUint64x2().GetElem(0)
}

// Store4 writes the first 4 samples of a vector.
func (v View) Store4(at int, s archsimd.Uint8x16) {
	*(*uint32)(unsafe.Add(v.start, at)) = s.AsUint32x4().GetElem(0)
}

// Store2 writes the first 2 samples of a vector.
func (v View) Store2(at int, s archsimd.Uint8x16) {
	*(*uint16)(unsafe.Add(v.start, at)) = s.AsUint16x8().GetElem(0)
}

// StorePair8 writes two groups of 8 samples.
//
// Parameters:
//   - first, second: refer to [View.LoadPair8].
//   - s: the samples.
func (v View) StorePair8(first, second int, s archsimd.Uint8x16) {
	v.Store8(first, s)
	*(*uint64)(unsafe.Add(v.start, second)) = s.AsUint64x2().GetElem(1)
}

// Put4 writes four samples. The lowest byte is the first sample.
func (v View) Put4(at int, s uint32) { *(*uint32)(unsafe.Add(v.start, at)) = s }

// Put2 writes two samples. The lowest byte is the first sample.
func (v View) Put2(at int, s uint16) { *(*uint16)(unsafe.Add(v.start, at)) = s }

// LoadPart reads 16, 8, 4 or 2 samples. The other bytes are zero.
//
// Parameters:
//   - width: the number of samples.
func (v View) LoadPart(at, width int) archsimd.Uint8x16 {
	switch width {
	case 16:
		return v.Load16(at)
	case 8:
		return v.Load8(at)
	case 4:
		return v.Load4(at)
	}
	return archsimd.BroadcastUint16x8(0).SetElem(0, *(*uint16)(unsafe.Add(v.start, at))).AsUint8x16()
}

// StorePart writes the first 16, 8, 4 or 2 samples of a vector.
//
// Parameters:
//   - width: the number of samples.
func (v View) StorePart(at, width int, s archsimd.Uint8x16) {
	switch width {
	case 16:
		v.Store16(at, s)
	case 8:
		v.Store8(at, s)
	case 4:
		v.Store4(at, s)
	default:
		v.Store2(at, s)
	}
}

// Code for blocks uses groups of 16 pixels. A group is one row of a block with 16 columns, or two rows of a block with 8 columns.
// The number of rows in a block with 8 columns is always even.

// LoadGroup reads a group of pixels.
//
// Parameters:
//   - at: the distance from the first pixel of the block.
//   - stride: the distance between two rows.
//   - width: the number of columns, 16 or 8.
func (v View) LoadGroup(at, stride, width int) archsimd.Uint8x16 {
	if width == 16 {
		return v.Load16(at)
	}
	return v.LoadPair8(at, at+stride)
}

// StoreGroup writes a group of pixels.
//
// Parameters:
//   - at, stride, width: refer to [View.LoadGroup].
//   - group: the group.
func (v View) StoreGroup(at, stride, width int, group archsimd.Uint8x16) {
	if width == 16 {
		v.Store16(at, group)
		return
	}
	v.StorePair8(at, at+stride, group)
}

// Mean2 calculates the average of two groups.
//
// Parameters:
//   - a, b: the groups.
//   - flip: zero to round up. If all bits are one, the result is the inverted average of the inverted pixels, which rounds down.
func Mean2(a, b, flip archsimd.Uint8x16) archsimd.Uint8x16 {
	return a.Xor(flip).Average(b.Xor(flip)).Xor(flip)
}

// Mean4 calculates the average of four groups.
//
// Parameters:
//   - a, b, c, d: the groups.
//   - flip: refer to [Mean2].
func Mean4(a, b, c, d, flip archsimd.Uint8x16) archsimd.Uint8x16 {
	a, b, c, d = a.Xor(flip), b.Xor(flip), c.Xor(flip), d.Xor(flip)
	first, second := a.Average(b), c.Average(d)
	// The average of the averages is one too large if they are different in the lowest bit and one of them is not exact.
	extra := a.Xor(b).Or(c.Xor(d)).And(first.Xor(second)).And(archsimd.BroadcastUint8x16(1))
	return first.Average(second).Sub(extra).Xor(flip)
}
