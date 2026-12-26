// vectors for amd64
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

package vec

import "simd/archsimd"

// These types are the vectors of the processor.
type (
	Float32x4 = archsimd.Float32x4
	Float64x2 = archsimd.Float64x2
	Int8x16   = archsimd.Int8x16
	Int16x8   = archsimd.Int16x8
	Int32x4   = archsimd.Int32x4
	Int64x2   = archsimd.Int64x2
	Mask8x16  = archsimd.Mask8x16
	Mask16x8  = archsimd.Mask16x8
	Mask32x4  = archsimd.Mask32x4
	Mask64x2  = archsimd.Mask64x2
	Uint8x16  = archsimd.Uint8x16
	Uint16x8  = archsimd.Uint16x8
	Uint32x4  = archsimd.Uint32x4
	Uint64x2  = archsimd.Uint64x2
	Float32x8 = archsimd.Float32x8
	Float64x4 = archsimd.Float64x4
	Int8x32   = archsimd.Int8x32
	Int16x16  = archsimd.Int16x16
	Int32x8   = archsimd.Int32x8
	Int64x4   = archsimd.Int64x4
	Mask8x32  = archsimd.Mask8x32
	Mask16x16 = archsimd.Mask16x16
	Mask32x8  = archsimd.Mask32x8
	Mask64x4  = archsimd.Mask64x4
	Uint8x32  = archsimd.Uint8x32
	Uint16x16 = archsimd.Uint16x16
	Uint32x8  = archsimd.Uint32x8
	Uint64x4  = archsimd.Uint64x4
)

// These are the names of the versions of functions in the tables of the package kernel.
const (
	NameAVX  = "avx"
	NameAVX2 = "avx2"
	NameFMA  = "fma3"
)

// HasAVX tells if the processor supports all operations with vectors of 128 bits.
func HasAVX() bool { return archsimd.X86.AVX() }

// HasAVX2 tells if the processor supports all operations with vectors of 256 bits.
func HasAVX2() bool { return archsimd.X86.AVX2() }

// HasFMA tells if the program can use the functions that round as the FMA3 assembly code of FFmpeg does.
func HasFMA() bool { return archsimd.X86.FMA() }

// ClearUpperHalves clears the upper halves of all vectors. Call it at the end of a function that uses vectors of 256 bits.
func ClearUpperHalves() { archsimd.ClearAVXUpperBits() }

// BroadcastFloat32x4 makes a vector with x in all elements.
func BroadcastFloat32x4(x float32) Float32x4 { return archsimd.BroadcastFloat32x4(x) }

// BroadcastFloat32x8 makes a vector with x in all elements.
func BroadcastFloat32x8(x float32) Float32x8 { return archsimd.BroadcastFloat32x8(x) }

// BroadcastFloat64x2 makes a vector with x in all elements.
func BroadcastFloat64x2(x float64) Float64x2 { return archsimd.BroadcastFloat64x2(x) }

// BroadcastFloat64x4 makes a vector with x in all elements.
func BroadcastFloat64x4(x float64) Float64x4 { return archsimd.BroadcastFloat64x4(x) }

// BroadcastInt16x16 makes a vector with x in all elements.
func BroadcastInt16x16(x int16) Int16x16 { return archsimd.BroadcastInt16x16(x) }

// BroadcastInt16x8 makes a vector with x in all elements.
func BroadcastInt16x8(x int16) Int16x8 { return archsimd.BroadcastInt16x8(x) }

// BroadcastInt32x4 makes a vector with x in all elements.
func BroadcastInt32x4(x int32) Int32x4 { return archsimd.BroadcastInt32x4(x) }

// BroadcastInt32x8 makes a vector with x in all elements.
func BroadcastInt32x8(x int32) Int32x8 { return archsimd.BroadcastInt32x8(x) }

// BroadcastInt64x2 makes a vector with x in all elements.
func BroadcastInt64x2(x int64) Int64x2 { return archsimd.BroadcastInt64x2(x) }

// BroadcastInt64x4 makes a vector with x in all elements.
func BroadcastInt64x4(x int64) Int64x4 { return archsimd.BroadcastInt64x4(x) }

// BroadcastInt8x16 makes a vector with x in all elements.
func BroadcastInt8x16(x int8) Int8x16 { return archsimd.BroadcastInt8x16(x) }

// BroadcastInt8x32 makes a vector with x in all elements.
func BroadcastInt8x32(x int8) Int8x32 { return archsimd.BroadcastInt8x32(x) }

// BroadcastUint16x16 makes a vector with x in all elements.
func BroadcastUint16x16(x uint16) Uint16x16 { return archsimd.BroadcastUint16x16(x) }

// BroadcastUint16x8 makes a vector with x in all elements.
func BroadcastUint16x8(x uint16) Uint16x8 { return archsimd.BroadcastUint16x8(x) }

// BroadcastUint32x4 makes a vector with x in all elements.
func BroadcastUint32x4(x uint32) Uint32x4 { return archsimd.BroadcastUint32x4(x) }

// BroadcastUint32x8 makes a vector with x in all elements.
func BroadcastUint32x8(x uint32) Uint32x8 { return archsimd.BroadcastUint32x8(x) }

// BroadcastUint64x2 makes a vector with x in all elements.
func BroadcastUint64x2(x uint64) Uint64x2 { return archsimd.BroadcastUint64x2(x) }

// BroadcastUint64x4 makes a vector with x in all elements.
func BroadcastUint64x4(x uint64) Uint64x4 { return archsimd.BroadcastUint64x4(x) }

// BroadcastUint8x16 makes a vector with x in all elements.
func BroadcastUint8x16(x uint8) Uint8x16 { return archsimd.BroadcastUint8x16(x) }

// BroadcastUint8x32 makes a vector with x in all elements.
func BroadcastUint8x32(x uint8) Uint8x32 { return archsimd.BroadcastUint8x32(x) }

// LoadFloat32x4 reads a vector from the start of a slice.
func LoadFloat32x4(s []float32) Float32x4 { return archsimd.LoadFloat32x4(s) }

// LoadFloat32x4Array reads a vector from an array.
func LoadFloat32x4Array(y *[4]float32) Float32x4 { return archsimd.LoadFloat32x4Array(y) }

// LoadFloat32x8 reads a vector from the start of a slice.
func LoadFloat32x8(s []float32) Float32x8 { return archsimd.LoadFloat32x8(s) }

// LoadFloat32x8Array reads a vector from an array.
func LoadFloat32x8Array(y *[8]float32) Float32x8 { return archsimd.LoadFloat32x8Array(y) }

// LoadFloat32x8Part reads a vector and the number of elements. If s is too short, the other elements are zero.
func LoadFloat32x8Part(s []float32) (Float32x8, int) { return archsimd.LoadFloat32x8Part(s) }

// LoadFloat64x2 reads a vector from the start of a slice.
func LoadFloat64x2(s []float64) Float64x2 { return archsimd.LoadFloat64x2(s) }

// LoadFloat64x2Array reads a vector from an array.
func LoadFloat64x2Array(y *[2]float64) Float64x2 { return archsimd.LoadFloat64x2Array(y) }

// LoadFloat64x4 reads a vector from the start of a slice.
func LoadFloat64x4(s []float64) Float64x4 { return archsimd.LoadFloat64x4(s) }

// LoadFloat64x4Array reads a vector from an array.
func LoadFloat64x4Array(y *[4]float64) Float64x4 { return archsimd.LoadFloat64x4Array(y) }

// LoadFloat64x4Part reads a vector and the number of elements. If s is too short, the other elements are zero.
func LoadFloat64x4Part(s []float64) (Float64x4, int) { return archsimd.LoadFloat64x4Part(s) }

// LoadInt16x16 reads a vector from the start of a slice.
func LoadInt16x16(s []int16) Int16x16 { return archsimd.LoadInt16x16(s) }

// LoadInt16x16Array reads a vector from an array.
func LoadInt16x16Array(y *[16]int16) Int16x16 { return archsimd.LoadInt16x16Array(y) }

// LoadInt16x16Part reads a vector and the number of elements. If s is too short, the other elements are zero.
func LoadInt16x16Part(s []int16) (Int16x16, int) { return archsimd.LoadInt16x16Part(s) }

// LoadInt16x8 reads a vector from the start of a slice.
func LoadInt16x8(s []int16) Int16x8 { return archsimd.LoadInt16x8(s) }

// LoadInt16x8Array reads a vector from an array.
func LoadInt16x8Array(y *[8]int16) Int16x8 { return archsimd.LoadInt16x8Array(y) }

// LoadInt32x4 reads a vector from the start of a slice.
func LoadInt32x4(s []int32) Int32x4 { return archsimd.LoadInt32x4(s) }

// LoadInt32x4Array reads a vector from an array.
func LoadInt32x4Array(y *[4]int32) Int32x4 { return archsimd.LoadInt32x4Array(y) }

// LoadInt32x8 reads a vector from the start of a slice.
func LoadInt32x8(s []int32) Int32x8 { return archsimd.LoadInt32x8(s) }

// LoadInt32x8Array reads a vector from an array.
func LoadInt32x8Array(y *[8]int32) Int32x8 { return archsimd.LoadInt32x8Array(y) }

// LoadInt64x2 reads a vector from the start of a slice.
func LoadInt64x2(s []int64) Int64x2 { return archsimd.LoadInt64x2(s) }

// LoadInt64x2Array reads a vector from an array.
func LoadInt64x2Array(y *[2]int64) Int64x2 { return archsimd.LoadInt64x2Array(y) }

// LoadInt64x4 reads a vector from the start of a slice.
func LoadInt64x4(s []int64) Int64x4 { return archsimd.LoadInt64x4(s) }

// LoadInt64x4Array reads a vector from an array.
func LoadInt64x4Array(y *[4]int64) Int64x4 { return archsimd.LoadInt64x4Array(y) }

// LoadInt8x16 reads a vector from the start of a slice.
func LoadInt8x16(s []int8) Int8x16 { return archsimd.LoadInt8x16(s) }

// LoadInt8x16Array reads a vector from an array.
func LoadInt8x16Array(y *[16]int8) Int8x16 { return archsimd.LoadInt8x16Array(y) }

// LoadInt8x32 reads a vector from the start of a slice.
func LoadInt8x32(s []int8) Int8x32 { return archsimd.LoadInt8x32(s) }

// LoadInt8x32Array reads a vector from an array.
func LoadInt8x32Array(y *[32]int8) Int8x32 { return archsimd.LoadInt8x32Array(y) }

// LoadUint16x16 reads a vector from the start of a slice.
func LoadUint16x16(s []uint16) Uint16x16 { return archsimd.LoadUint16x16(s) }

// LoadUint16x16Array reads a vector from an array.
func LoadUint16x16Array(y *[16]uint16) Uint16x16 { return archsimd.LoadUint16x16Array(y) }

// LoadUint16x8 reads a vector from the start of a slice.
func LoadUint16x8(s []uint16) Uint16x8 { return archsimd.LoadUint16x8(s) }

// LoadUint16x8Array reads a vector from an array.
func LoadUint16x8Array(y *[8]uint16) Uint16x8 { return archsimd.LoadUint16x8Array(y) }

// LoadUint32x4 reads a vector from the start of a slice.
func LoadUint32x4(s []uint32) Uint32x4 { return archsimd.LoadUint32x4(s) }

// LoadUint32x4Array reads a vector from an array.
func LoadUint32x4Array(y *[4]uint32) Uint32x4 { return archsimd.LoadUint32x4Array(y) }

// LoadUint32x8 reads a vector from the start of a slice.
func LoadUint32x8(s []uint32) Uint32x8 { return archsimd.LoadUint32x8(s) }

// LoadUint32x8Array reads a vector from an array.
func LoadUint32x8Array(y *[8]uint32) Uint32x8 { return archsimd.LoadUint32x8Array(y) }

// LoadUint64x2 reads a vector from the start of a slice.
func LoadUint64x2(s []uint64) Uint64x2 { return archsimd.LoadUint64x2(s) }

// LoadUint64x2Array reads a vector from an array.
func LoadUint64x2Array(y *[2]uint64) Uint64x2 { return archsimd.LoadUint64x2Array(y) }

// LoadUint64x4 reads a vector from the start of a slice.
func LoadUint64x4(s []uint64) Uint64x4 { return archsimd.LoadUint64x4(s) }

// LoadUint64x4Array reads a vector from an array.
func LoadUint64x4Array(y *[4]uint64) Uint64x4 { return archsimd.LoadUint64x4Array(y) }

// LoadUint8x16 reads a vector from the start of a slice.
func LoadUint8x16(s []uint8) Uint8x16 { return archsimd.LoadUint8x16(s) }

// LoadUint8x16Array reads a vector from an array.
func LoadUint8x16Array(y *[16]uint8) Uint8x16 { return archsimd.LoadUint8x16Array(y) }

// LoadUint8x32 reads a vector from the start of a slice.
func LoadUint8x32(s []uint8) Uint8x32 { return archsimd.LoadUint8x32(s) }

// LoadUint8x32Array reads a vector from an array.
func LoadUint8x32Array(y *[32]uint8) Uint8x32 { return archsimd.LoadUint8x32Array(y) }
