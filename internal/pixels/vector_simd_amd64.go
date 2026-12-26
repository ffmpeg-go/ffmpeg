// Conversion of vectors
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
	"encoding/binary"
	"simd/archsimd"
	"unsafe"
)

// LowBytes selects the lower bytes of the eight 16-bit values in a vector, for PermuteOrZero. The other bytes become zero.
var LowBytes = [16]int8{0, 2, 4, 6, 8, 10, 12, 14, -1, -1, -1, -1, -1, -1, -1, -1}

// highBytes does the same as [LowBytes], but the bytes go to the upper half.
var highBytes = [16]int8{-1, -1, -1, -1, -1, -1, -1, -1, 0, 2, 4, 6, 8, 10, 12, 14}

// ToBytes changes 16-bit values to bytes. All values must be from 0 to 255.
//
// Parameters:
//   - v: the values.
func ToBytes(v archsimd.Uint16x16) archsimd.Uint8x16 {
	low := v.GetLo().AsUint8x16().PermuteOrZero(archsimd.LoadInt8x16Array(&LowBytes))
	return low.Or(v.GetHi().AsUint8x16().PermuteOrZero(archsimd.LoadInt8x16Array(&highBytes)))
}

// LimitToBytes changes 16-bit values to bytes. It limits them to the range of a byte.
//
// Parameters:
//   - v: the values.
func LimitToBytes(v archsimd.Int16x16) archsimd.Uint8x16 {
	return ToBytes(v.Max(archsimd.BroadcastInt16x16(0)).Min(archsimd.BroadcastInt16x16(255)).ToBits())
}

// WordRows has eight rows with eight numbers of 16 bits.
type WordRows [8]archsimd.Int16x8

// Transpose exchanges the rows and the columns. Each step puts row n+4 between the numbers of row n.
func (r *WordRows) Transpose() {
	for range 3 {
		r[0], r[1], r[2], r[3], r[4], r[5], r[6], r[7] = r[0].InterleaveLo(r[4]), r[0].InterleaveHi(r[4]),
			r[1].InterleaveLo(r[5]), r[1].InterleaveHi(r[5]), r[2].InterleaveLo(r[6]), r[2].InterleaveHi(r[6]),
			r[3].InterleaveLo(r[7]), r[3].InterleaveHi(r[7])
	}
}

// LimitWords limits 16-bit values to the range of a sample.
//
// Parameters:
//   - v: the values.
//   - most: the largest value of a sample.
func LimitWords(v, most archsimd.Int16x16) archsimd.Uint16x16 {
	return v.Max(archsimd.Int16x16{}).Min(most).ToBits()
}

// Signed returns the same memory with the type int16. The values must have a maximum of 15 bits.
//
// Parameters:
//   - list: the memory.
func Signed(list []uint16) []int16 {
	return unsafe.Slice((*int16)(unsafe.Pointer(unsafe.SliceData(list))), len(list))
}

// JoinFactors makes the element of a vector for the function DotProductPairs.
//
// Parameters:
//   - a, b: the factors.
func JoinFactors(a, b int16) int32 { return int32(uint16(a)) | int32(b)<<16 }

// StoreBytes writes the first samples of a vector.
//
// Parameters:
//   - dst: the output.
//   - v: the samples.
//   - width: the number of samples. If it is larger than 32, the function writes 32 samples.
func StoreBytes(dst []uint8, v archsimd.Uint8x32, width int) {
	if width >= 32 {
		v.Store(dst)
		return
	}
	part := v.GetLo()
	if width&16 != 0 {
		part.Store(dst)
		dst, part = dst[16:], v.GetHi()
	}
	StoreFewBytes(dst, part, width&15)
}

// StoreFewBytes writes the first samples of a small vector.
//
// Parameters:
//   - dst, v: refer to [StoreBytes].
//   - width: the number of samples. If it is larger than 16, the function writes 16 samples.
func StoreFewBytes(dst []uint8, v archsimd.Uint8x16, width int) {
	if width >= 16 {
		v.Store(dst)
		return
	}
	rest := v.AsUint64x2().GetElem(0)
	if width&8 != 0 {
		binary.LittleEndian.PutUint64(dst, rest)
		dst, rest = dst[8:], v.AsUint64x2().GetElem(1)
	}
	if width&4 != 0 {
		binary.LittleEndian.PutUint32(dst, uint32(rest))
		dst, rest = dst[4:], rest>>32
	}
	if width&2 != 0 {
		binary.LittleEndian.PutUint16(dst, uint16(rest))
		dst, rest = dst[2:], rest>>16
	}
	if width&1 != 0 {
		dst[0] = uint8(rest)
	}
}

// LoadFewBytes reads the first samples of a small vector. The other samples are zero.
//
// Parameters:
//   - src: the samples.
//   - width: the number of samples. The function reads 2, 4, 8 or 16 samples, whichever is sufficient.
func LoadFewBytes(src []uint8, width int) archsimd.Uint8x16 {
	first := uint64(0)
	switch {
	case width > 8:
		return archsimd.LoadUint8x16(src)
	case width > 4:
		first = binary.LittleEndian.Uint64(src)
	case width > 2:
		first = uint64(binary.LittleEndian.Uint32(src))
	default:
		first = uint64(binary.LittleEndian.Uint16(src))
	}
	return archsimd.Uint64x2{}.SetElem(0, first).AsUint8x16()
}

// StoreWords writes the first samples of a vector.
//
// Parameters:
//   - dst: the output.
//   - v: the samples.
//   - width: the number of samples. If it is larger than 16, the function writes 16 samples.
func StoreWords(dst []uint16, v archsimd.Uint16x16, width int) {
	if width >= 16 {
		v.Store(dst)
		return
	}
	part := v.GetLo()
	if width&8 != 0 {
		part.Store(dst)
		dst, part = dst[8:], v.GetHi()
	}
	if width&4 != 0 {
		dst[0], dst[1], dst[2], dst[3] = part.GetElem(0), part.GetElem(1), part.GetElem(2), part.GetElem(3)
		dst, part = dst[4:], part.AsUint64x2().InterleaveHi(part.AsUint64x2()).AsUint16x8()
	}
	if width&2 != 0 {
		dst[0], dst[1] = part.GetElem(0), part.GetElem(1)
		dst, part = dst[2:], part.AsUint32x4().PermuteScalars(1, 1, 1, 1).AsUint16x8()
	}
	if width&1 != 0 {
		dst[0] = part.GetElem(0)
	}
}
