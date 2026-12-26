// vectors for arm64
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

// The types with 128 bits contain one vector of the processor, and the types with 256 bits contain two. The methods have the
// names and the results of the methods in the package archsimd for amd64.
type (
	Float32x4 struct{ v archsimd.Float32x4 }
	Float64x2 struct{ v archsimd.Float64x2 }
	Int8x16   struct{ v archsimd.Int8x16 }
	Int16x8   struct{ v archsimd.Int16x8 }
	Int32x4   struct{ v archsimd.Int32x4 }
	Int64x2   struct{ v archsimd.Int64x2 }
	Mask8x16  struct{ v archsimd.Mask8x16 }
	Mask16x8  struct{ v archsimd.Mask16x8 }
	Mask32x4  struct{ v archsimd.Mask32x4 }
	Mask64x2  struct{ v archsimd.Mask64x2 }
	Uint8x16  struct{ v archsimd.Uint8x16 }
	Uint16x8  struct{ v archsimd.Uint16x8 }
	Uint32x4  struct{ v archsimd.Uint32x4 }
	Uint64x2  struct{ v archsimd.Uint64x2 }
	Float32x8 struct{ lo, hi archsimd.Float32x4 }
	Float64x4 struct{ lo, hi archsimd.Float64x2 }
	Int8x32   struct{ lo, hi archsimd.Int8x16 }
	Int16x16  struct{ lo, hi archsimd.Int16x8 }
	Int32x8   struct{ lo, hi archsimd.Int32x4 }
	Int64x4   struct{ lo, hi archsimd.Int64x2 }
	Mask8x32  struct{ lo, hi archsimd.Mask8x16 }
	Mask16x16 struct{ lo, hi archsimd.Mask16x8 }
	Mask32x8  struct{ lo, hi archsimd.Mask32x4 }
	Mask64x4  struct{ lo, hi archsimd.Mask64x2 }
	Uint8x32  struct{ lo, hi archsimd.Uint8x16 }
	Uint16x16 struct{ lo, hi archsimd.Uint16x8 }
	Uint32x8  struct{ lo, hi archsimd.Uint32x4 }
	Uint64x4  struct{ lo, hi archsimd.Uint64x2 }
)

// These are the names of the versions of functions in the tables of the package kernel.
const (
	NameAVX  = "neon"
	NameAVX2 = "neon"
	NameFMA  = "fma3"
)

// HasAVX tells if the processor supports all operations with vectors of 128 bits.
func HasAVX() bool { return true }

// HasAVX2 tells if the processor supports all operations with vectors of 256 bits.
func HasAVX2() bool { return true }

// HasFMA tells if the program can use the functions that round as the FMA3 assembly code of FFmpeg does. On arm64, it must not,
// because the output must agree with the C code of FFmpeg. The processor supports the method MulAdd.
func HasFMA() bool { return false }

// ClearUpperHalves does nothing. The processor has only one type of vector instructions.
func ClearUpperHalves() {}

var (
	laneBits  = [4]uint32{1, 2, 4, 8}                                     // One bit for each element of a mask.
	evenSigns = [4]uint32{1 << 31, 0, 1 << 31, 0}                         // The signs of the even elements.
	byteOrder = [16]uint8{0, 1, 2, 3, 0, 1, 2, 3, 0, 1, 2, 3, 0, 1, 2, 3} // The positions of the bytes in an element.
)

// joinLow joins the lower halves of two vectors.
//
// Parameters:
//   - a, b: the vectors.
func joinLow(a, b archsimd.Uint32x4) archsimd.Uint32x4 {
	return a.ReshapeToUint64s().InterleaveLo(b.ReshapeToUint64s()).ReshapeToUint32s()
}

// shuffle selects two elements of a vector and two elements of another vector.
//
// Parameters:
//   - x, y: the vectors.
//   - order: the four indices. Each one has four bits, and the first one has the highest bits. The indices 4 to 7 are for y.
func shuffle(x, y archsimd.Uint32x4, order uint16) archsimd.Uint32x4 {
	positions := archsimd.Uint32x4{}.SetElem(0, uint32(order>>12)).SetElem(1, uint32(order>>8&15)).
		SetElem(2, uint32(order>>4&15)).SetElem(3, uint32(order&15))
	return lookup(x, y, positions)
}

// lookup returns the elements at the positions in two vectors.
//
// Parameters:
//   - x, y: the vectors.
//   - positions: the positions. The first element of y has the position 4.
func lookup(x, y, positions archsimd.Uint32x4) archsimd.Uint32x4 {
	// A position out of the range of a vector gives zero.
	bytes := positions.Mul(archsimd.BroadcastUint32x4(0x04040404)).ReshapeToUint8s().Add(archsimd.LoadUint8x16Array(&byteOrder))
	return x.ReshapeToUint8s().LookupOrZero(bytes).Or(y.ReshapeToUint8s().LookupOrZero(bytes.Sub(archsimd.BroadcastUint8x16(16)))).
		ReshapeToUint32s()
}

// permute returns eight elements of two vectors.
//
// Parameters:
//   - x, y: the vectors.
//   - indices: the positions of the elements. The first element of y has the position 4.
func permute(x, y archsimd.Uint32x4, indices Uint32x8) (low, high archsimd.Uint32x4) {
	used := archsimd.BroadcastUint32x4(7) // The other bits of an index have no effect.
	return lookup(x, y, indices.lo.And(used)), lookup(x, y, indices.hi.And(used))
}

// BroadcastFloat32x4 makes a vector with x in all elements.
func BroadcastFloat32x4(x float32) Float32x4 {
	return Float32x4{archsimd.BroadcastFloat32x4(x)}
}

// BroadcastFloat32x8 makes a vector with x in all elements.
func BroadcastFloat32x8(x float32) Float32x8 {
	v := archsimd.BroadcastFloat32x4(x)
	return Float32x8{v, v}
}

// BroadcastFloat64x2 makes a vector with x in all elements.
func BroadcastFloat64x2(x float64) Float64x2 {
	return Float64x2{archsimd.BroadcastFloat64x2(x)}
}

// BroadcastFloat64x4 makes a vector with x in all elements.
func BroadcastFloat64x4(x float64) Float64x4 {
	v := archsimd.BroadcastFloat64x2(x)
	return Float64x4{v, v}
}

// BroadcastInt16x16 makes a vector with x in all elements.
func BroadcastInt16x16(x int16) Int16x16 {
	v := archsimd.BroadcastInt16x8(x)
	return Int16x16{v, v}
}

// BroadcastInt16x8 makes a vector with x in all elements.
func BroadcastInt16x8(x int16) Int16x8 {
	return Int16x8{archsimd.BroadcastInt16x8(x)}
}

// BroadcastInt32x4 makes a vector with x in all elements.
func BroadcastInt32x4(x int32) Int32x4 {
	return Int32x4{archsimd.BroadcastInt32x4(x)}
}

// BroadcastInt32x8 makes a vector with x in all elements.
func BroadcastInt32x8(x int32) Int32x8 {
	v := archsimd.BroadcastInt32x4(x)
	return Int32x8{v, v}
}

// BroadcastInt64x2 makes a vector with x in all elements.
func BroadcastInt64x2(x int64) Int64x2 {
	return Int64x2{archsimd.BroadcastInt64x2(x)}
}

// BroadcastInt64x4 makes a vector with x in all elements.
func BroadcastInt64x4(x int64) Int64x4 {
	v := archsimd.BroadcastInt64x2(x)
	return Int64x4{v, v}
}

// BroadcastInt8x16 makes a vector with x in all elements.
func BroadcastInt8x16(x int8) Int8x16 {
	return Int8x16{archsimd.BroadcastInt8x16(x)}
}

// BroadcastInt8x32 makes a vector with x in all elements.
func BroadcastInt8x32(x int8) Int8x32 {
	v := archsimd.BroadcastInt8x16(x)
	return Int8x32{v, v}
}

// BroadcastUint16x16 makes a vector with x in all elements.
func BroadcastUint16x16(x uint16) Uint16x16 {
	v := archsimd.BroadcastUint16x8(x)
	return Uint16x16{v, v}
}

// BroadcastUint16x8 makes a vector with x in all elements.
func BroadcastUint16x8(x uint16) Uint16x8 {
	return Uint16x8{archsimd.BroadcastUint16x8(x)}
}

// BroadcastUint32x4 makes a vector with x in all elements.
func BroadcastUint32x4(x uint32) Uint32x4 {
	return Uint32x4{archsimd.BroadcastUint32x4(x)}
}

// BroadcastUint32x8 makes a vector with x in all elements.
func BroadcastUint32x8(x uint32) Uint32x8 {
	v := archsimd.BroadcastUint32x4(x)
	return Uint32x8{v, v}
}

// BroadcastUint64x2 makes a vector with x in all elements.
func BroadcastUint64x2(x uint64) Uint64x2 {
	return Uint64x2{archsimd.BroadcastUint64x2(x)}
}

// BroadcastUint64x4 makes a vector with x in all elements.
func BroadcastUint64x4(x uint64) Uint64x4 {
	v := archsimd.BroadcastUint64x2(x)
	return Uint64x4{v, v}
}

// BroadcastUint8x16 makes a vector with x in all elements.
func BroadcastUint8x16(x uint8) Uint8x16 {
	return Uint8x16{archsimd.BroadcastUint8x16(x)}
}

// BroadcastUint8x32 makes a vector with x in all elements.
func BroadcastUint8x32(x uint8) Uint8x32 {
	v := archsimd.BroadcastUint8x16(x)
	return Uint8x32{v, v}
}

// LoadFloat32x4 reads a vector from the start of a slice.
func LoadFloat32x4(s []float32) Float32x4 {
	return Float32x4{archsimd.LoadFloat32x4(s)}
}

// LoadFloat32x4Array reads a vector from an array.
func LoadFloat32x4Array(y *[4]float32) Float32x4 {
	return Float32x4{archsimd.LoadFloat32x4Array(y)}
}

// LoadFloat32x8 reads a vector from the start of a slice.
func LoadFloat32x8(s []float32) Float32x8 {
	s = s[:8]
	return Float32x8{archsimd.LoadFloat32x4(s), archsimd.LoadFloat32x4(s[4:])}
}

// LoadFloat32x8Array reads a vector from an array.
func LoadFloat32x8Array(y *[8]float32) Float32x8 {
	return Float32x8{archsimd.LoadFloat32x4(y[:]), archsimd.LoadFloat32x4(y[4:])}
}

// LoadFloat32x8Part reads a vector and the number of elements. If s is too short, the other elements are zero.
func LoadFloat32x8Part(s []float32) (Float32x8, int) {
	if len(s) >= 8 {
		return LoadFloat32x8(s), 8
	}
	var all [8]float32
	count := copy(all[:], s)
	return LoadFloat32x8Array(&all), count
}

// LoadFloat64x2 reads a vector from the start of a slice.
func LoadFloat64x2(s []float64) Float64x2 {
	return Float64x2{archsimd.LoadFloat64x2(s)}
}

// LoadFloat64x2Array reads a vector from an array.
func LoadFloat64x2Array(y *[2]float64) Float64x2 {
	return Float64x2{archsimd.LoadFloat64x2Array(y)}
}

// LoadFloat64x4 reads a vector from the start of a slice.
func LoadFloat64x4(s []float64) Float64x4 {
	s = s[:4]
	return Float64x4{archsimd.LoadFloat64x2(s), archsimd.LoadFloat64x2(s[2:])}
}

// LoadFloat64x4Array reads a vector from an array.
func LoadFloat64x4Array(y *[4]float64) Float64x4 {
	return Float64x4{archsimd.LoadFloat64x2(y[:]), archsimd.LoadFloat64x2(y[2:])}
}

// LoadFloat64x4Part reads a vector and the number of elements. If s is too short, the other elements are zero.
func LoadFloat64x4Part(s []float64) (Float64x4, int) {
	if len(s) >= 4 {
		return LoadFloat64x4(s), 4
	}
	var all [4]float64
	count := copy(all[:], s)
	return LoadFloat64x4Array(&all), count
}

// LoadInt16x16 reads a vector from the start of a slice.
func LoadInt16x16(s []int16) Int16x16 {
	s = s[:16]
	return Int16x16{archsimd.LoadInt16x8(s), archsimd.LoadInt16x8(s[8:])}
}

// LoadInt16x16Array reads a vector from an array.
func LoadInt16x16Array(y *[16]int16) Int16x16 {
	return Int16x16{archsimd.LoadInt16x8(y[:]), archsimd.LoadInt16x8(y[8:])}
}

// LoadInt16x16Part reads a vector and the number of elements. If s is too short, the other elements are zero.
func LoadInt16x16Part(s []int16) (Int16x16, int) {
	if len(s) >= 16 {
		return LoadInt16x16(s), 16
	}
	var all [16]int16
	count := copy(all[:], s)
	return LoadInt16x16Array(&all), count
}

// LoadInt16x8 reads a vector from the start of a slice.
func LoadInt16x8(s []int16) Int16x8 {
	return Int16x8{archsimd.LoadInt16x8(s)}
}

// LoadInt16x8Array reads a vector from an array.
func LoadInt16x8Array(y *[8]int16) Int16x8 {
	return Int16x8{archsimd.LoadInt16x8Array(y)}
}

// LoadInt32x4 reads a vector from the start of a slice.
func LoadInt32x4(s []int32) Int32x4 {
	return Int32x4{archsimd.LoadInt32x4(s)}
}

// LoadInt32x4Array reads a vector from an array.
func LoadInt32x4Array(y *[4]int32) Int32x4 {
	return Int32x4{archsimd.LoadInt32x4Array(y)}
}

// LoadInt32x8 reads a vector from the start of a slice.
func LoadInt32x8(s []int32) Int32x8 {
	s = s[:8]
	return Int32x8{archsimd.LoadInt32x4(s), archsimd.LoadInt32x4(s[4:])}
}

// LoadInt32x8Array reads a vector from an array.
func LoadInt32x8Array(y *[8]int32) Int32x8 {
	return Int32x8{archsimd.LoadInt32x4(y[:]), archsimd.LoadInt32x4(y[4:])}
}

// LoadInt64x2 reads a vector from the start of a slice.
func LoadInt64x2(s []int64) Int64x2 {
	return Int64x2{archsimd.LoadInt64x2(s)}
}

// LoadInt64x2Array reads a vector from an array.
func LoadInt64x2Array(y *[2]int64) Int64x2 {
	return Int64x2{archsimd.LoadInt64x2Array(y)}
}

// LoadInt64x4 reads a vector from the start of a slice.
func LoadInt64x4(s []int64) Int64x4 {
	s = s[:4]
	return Int64x4{archsimd.LoadInt64x2(s), archsimd.LoadInt64x2(s[2:])}
}

// LoadInt64x4Array reads a vector from an array.
func LoadInt64x4Array(y *[4]int64) Int64x4 {
	return Int64x4{archsimd.LoadInt64x2(y[:]), archsimd.LoadInt64x2(y[2:])}
}

// LoadInt8x16 reads a vector from the start of a slice.
func LoadInt8x16(s []int8) Int8x16 {
	return Int8x16{archsimd.LoadInt8x16(s)}
}

// LoadInt8x16Array reads a vector from an array.
func LoadInt8x16Array(y *[16]int8) Int8x16 {
	return Int8x16{archsimd.LoadInt8x16Array(y)}
}

// LoadInt8x32 reads a vector from the start of a slice.
func LoadInt8x32(s []int8) Int8x32 {
	s = s[:32]
	return Int8x32{archsimd.LoadInt8x16(s), archsimd.LoadInt8x16(s[16:])}
}

// LoadInt8x32Array reads a vector from an array.
func LoadInt8x32Array(y *[32]int8) Int8x32 {
	return Int8x32{archsimd.LoadInt8x16(y[:]), archsimd.LoadInt8x16(y[16:])}
}

// LoadUint16x16 reads a vector from the start of a slice.
func LoadUint16x16(s []uint16) Uint16x16 {
	s = s[:16]
	return Uint16x16{archsimd.LoadUint16x8(s), archsimd.LoadUint16x8(s[8:])}
}

// LoadUint16x16Array reads a vector from an array.
func LoadUint16x16Array(y *[16]uint16) Uint16x16 {
	return Uint16x16{archsimd.LoadUint16x8(y[:]), archsimd.LoadUint16x8(y[8:])}
}

// LoadUint16x8 reads a vector from the start of a slice.
func LoadUint16x8(s []uint16) Uint16x8 {
	return Uint16x8{archsimd.LoadUint16x8(s)}
}

// LoadUint16x8Array reads a vector from an array.
func LoadUint16x8Array(y *[8]uint16) Uint16x8 {
	return Uint16x8{archsimd.LoadUint16x8Array(y)}
}

// LoadUint32x4 reads a vector from the start of a slice.
func LoadUint32x4(s []uint32) Uint32x4 {
	return Uint32x4{archsimd.LoadUint32x4(s)}
}

// LoadUint32x4Array reads a vector from an array.
func LoadUint32x4Array(y *[4]uint32) Uint32x4 {
	return Uint32x4{archsimd.LoadUint32x4Array(y)}
}

// LoadUint32x8 reads a vector from the start of a slice.
func LoadUint32x8(s []uint32) Uint32x8 {
	s = s[:8]
	return Uint32x8{archsimd.LoadUint32x4(s), archsimd.LoadUint32x4(s[4:])}
}

// LoadUint32x8Array reads a vector from an array.
func LoadUint32x8Array(y *[8]uint32) Uint32x8 {
	return Uint32x8{archsimd.LoadUint32x4(y[:]), archsimd.LoadUint32x4(y[4:])}
}

// LoadUint64x2 reads a vector from the start of a slice.
func LoadUint64x2(s []uint64) Uint64x2 {
	return Uint64x2{archsimd.LoadUint64x2(s)}
}

// LoadUint64x2Array reads a vector from an array.
func LoadUint64x2Array(y *[2]uint64) Uint64x2 {
	return Uint64x2{archsimd.LoadUint64x2Array(y)}
}

// LoadUint64x4 reads a vector from the start of a slice.
func LoadUint64x4(s []uint64) Uint64x4 {
	s = s[:4]
	return Uint64x4{archsimd.LoadUint64x2(s), archsimd.LoadUint64x2(s[2:])}
}

// LoadUint64x4Array reads a vector from an array.
func LoadUint64x4Array(y *[4]uint64) Uint64x4 {
	return Uint64x4{archsimd.LoadUint64x2(y[:]), archsimd.LoadUint64x2(y[2:])}
}

// LoadUint8x16 reads a vector from the start of a slice.
func LoadUint8x16(s []uint8) Uint8x16 {
	return Uint8x16{archsimd.LoadUint8x16(s)}
}

// LoadUint8x16Array reads a vector from an array.
func LoadUint8x16Array(y *[16]uint8) Uint8x16 {
	return Uint8x16{archsimd.LoadUint8x16Array(y)}
}

// LoadUint8x32 reads a vector from the start of a slice.
func LoadUint8x32(s []uint8) Uint8x32 {
	s = s[:32]
	return Uint8x32{archsimd.LoadUint8x16(s), archsimd.LoadUint8x16(s[16:])}
}

// LoadUint8x32Array reads a vector from an array.
func LoadUint8x32Array(y *[32]uint8) Uint8x32 {
	return Uint8x32{archsimd.LoadUint8x16(y[:]), archsimd.LoadUint8x16(y[16:])}
}

// Add is the method of the vectors for amd64.
func (x Float32x4) Add(y Float32x4) Float32x4 {
	return Float32x4{x.v.Add(y.v)}
}

// AddOddSubEven adds the odd elements and subtracts the even elements.
func (x Float32x4) AddOddSubEven(y Float32x4) Float32x4 {
	return Float32x4{x.v.Add(y.v.ToBits().Xor(archsimd.LoadUint32x4Array(&evenSigns)).BitsToFloat32())}
}

// AsUint32x4 is the method of the vectors for amd64.
func (x Float32x4) AsUint32x4() Uint32x4 {
	return Uint32x4{x.v.ToBits()}
}

// ConcatPermuteScalars returns the elements a and b of x, and c and d of y. The indices from 4 (from 2 for 64 bits) select the elements of y.
func (x Float32x4) ConcatPermuteScalars(a, b, c, d uint8, y Float32x4) Float32x4 {
	return Float32x4{shuffle(x.v.ToBits(), y.v.ToBits(), uint16(a)<<12|uint16(b)<<8|uint16(c)<<4|uint16(d)).BitsToFloat32()}
}

// ConvertToFloat64 is the method of the vectors for amd64.
func (x Float32x4) ConvertToFloat64() Float64x4 {
	return Float64x4{x.v.ConvertLo2ToFloat64(), x.v.HiToLo().ConvertLo2ToFloat64()}
}

// ConvertToInt32 is the method of the vectors for amd64.
func (x Float32x4) ConvertToInt32() Int32x4 {
	return Int32x4{x.v.ConvertToInt32()}
}

// Div is the method of the vectors for amd64.
func (x Float32x4) Div(y Float32x4) Float32x4 {
	return Float32x4{x.v.Div(y.v)}
}

// GetElem is the method of the vectors for amd64.
func (x Float32x4) GetElem(index uint8) float32 {
	return x.v.GetElem(index)
}

// Greater is the method of the vectors for amd64.
func (x Float32x4) Greater(y Float32x4) Mask32x4 {
	return Mask32x4{x.v.Greater(y.v)}
}

// Max returns the larger elements. If a floating-point value is not a number, the result is the element of y.
func (x Float32x4) Max(y Float32x4) Float32x4 {
	return Float32x4{x.v.IfElse(x.v.Greater(y.v), y.v)}
}

// Min returns the smaller elements. If a floating-point value is not a number, the result is the element of y.
func (x Float32x4) Min(y Float32x4) Float32x4 {
	return Float32x4{x.v.IfElse(x.v.Less(y.v), y.v)}
}

// Mul is the method of the vectors for amd64.
func (x Float32x4) Mul(y Float32x4) Float32x4 {
	return Float32x4{x.v.Mul(y.v)}
}

// MulAdd is the method of the vectors for amd64.
func (x Float32x4) MulAdd(y, z Float32x4) Float32x4 {
	return Float32x4{x.v.MulAdd(y.v, z.v)}
}

// Round is the method of the vectors for amd64.
func (x Float32x4) Round() Float32x4 {
	return Float32x4{x.v.Round()}
}

// Store is the method of the vectors for amd64.
func (x Float32x4) Store(s []float32) {
	x.v.Store(s)
}

// StoreArray is the method of the vectors for amd64.
func (x Float32x4) StoreArray(y *[4]float32) {
	x.v.StoreArray(y)
}

// Sub is the method of the vectors for amd64.
func (x Float32x4) Sub(y Float32x4) Float32x4 {
	return Float32x4{x.v.Sub(y.v)}
}

// ToBits is the method of the vectors for amd64.
func (x Float32x4) ToBits() Uint32x4 {
	return Uint32x4{x.v.ToBits()}
}

// Add is the method of the vectors for amd64.
func (x Float64x2) Add(y Float64x2) Float64x2 {
	return Float64x2{x.v.Add(y.v)}
}

// ConcatPermuteScalars returns the elements a and b of x, and c and d of y. The indices from 4 (from 2 for 64 bits) select the elements of y.
func (x Float64x2) ConcatPermuteScalars(a, b uint8, y Float64x2) Float64x2 {
	values := [4]float64{x.v.GetElem(0), x.v.GetElem(1), y.v.GetElem(0), y.v.GetElem(1)}
	return Float64x2{x.v.SetElem(0, values[a]).SetElem(1, values[b])}
}

// ConvertToFloat32 is the method of the vectors for amd64.
func (x Float64x2) ConvertToFloat32() Float32x4 {
	return Float32x4{x.v.ConvertToFloat32()}
}

// MulAdd is the method of the vectors for amd64.
func (x Float64x2) MulAdd(y, z Float64x2) Float64x2 {
	return Float64x2{x.v.MulAdd(y.v, z.v)}
}

// Store is the method of the vectors for amd64.
func (x Float64x2) Store(s []float64) {
	x.v.Store(s)
}

// StoreArray is the method of the vectors for amd64.
func (x Float64x2) StoreArray(y *[2]float64) {
	x.v.StoreArray(y)
}

// Sub is the method of the vectors for amd64.
func (x Float64x2) Sub(y Float64x2) Float64x2 {
	return Float64x2{x.v.Sub(y.v)}
}

// ToBits is the method of the vectors for amd64.
func (x Float64x2) ToBits() Uint64x2 {
	return Uint64x2{x.v.ToBits()}
}

// AddSaturated is the method of the vectors for amd64.
func (x Int8x16) AddSaturated(y Int8x16) Int8x16 {
	return Int8x16{x.v.AddSaturated(y.v)}
}

// ExtendToInt16 is the method of the vectors for amd64.
func (x Int8x16) ExtendToInt16() Int16x16 {
	return Int16x16{x.v.ExtendLo8ToInt16(), x.v.HiToLo().ExtendLo8ToInt16()}
}

// Store is the method of the vectors for amd64.
func (x Int8x16) Store(s []int8) {
	x.v.Store(s)
}

// StoreArray is the method of the vectors for amd64.
func (x Int8x16) StoreArray(y *[16]int8) {
	x.v.StoreArray(y)
}

// SubSaturated is the method of the vectors for amd64.
func (x Int8x16) SubSaturated(y Int8x16) Int8x16 {
	return Int8x16{x.v.SubSaturated(y.v)}
}

// ToBits is the method of the vectors for amd64.
func (x Int8x16) ToBits() Uint8x16 {
	return Uint8x16{x.v.ToBits()}
}

// Abs is the method of the vectors for amd64.
func (x Int16x8) Abs() Int16x8 {
	return Int16x8{x.v.Abs()}
}

// Add is the method of the vectors for amd64.
func (x Int16x8) Add(y Int16x8) Int16x8 {
	return Int16x8{x.v.Add(y.v)}
}

// AddSaturated is the method of the vectors for amd64.
func (x Int16x8) AddSaturated(y Int16x8) Int16x8 {
	return Int16x8{x.v.AddSaturated(y.v)}
}

// AsInt64x2 is the method of the vectors for amd64.
func (x Int16x8) AsInt64x2() Int64x2 {
	return Int64x2{x.v.ToBits().ReshapeToUint64s().BitsToInt64()}
}

// AsUint16x8 is the method of the vectors for amd64.
func (x Int16x8) AsUint16x8() Uint16x8 {
	return Uint16x8{x.v.ToBits()}
}

// AsUint64x2 is the method of the vectors for amd64.
func (x Int16x8) AsUint64x2() Uint64x2 {
	return Uint64x2{x.v.ToBits().ReshapeToUint64s()}
}

// AsUint8x16 is the method of the vectors for amd64.
func (x Int16x8) AsUint8x16() Uint8x16 {
	return Uint8x16{x.v.ToBits().ReshapeToUint8s()}
}

// DotProductPairs multiplies the elements and adds the products of adjacent elements.
func (x Int16x8) DotProductPairs(y Int16x8) Int32x4 {
	return Int32x4{x.v.MulWidenLo(y.v).ConcatAddPairs(x.v.HiToLo().MulWidenLo(y.v.HiToLo()))}
}

// ExtendToInt32 is the method of the vectors for amd64.
func (x Int16x8) ExtendToInt32() Int32x8 {
	return Int32x8{x.v.ExtendLo4ToInt32(), x.v.HiToLo().ExtendLo4ToInt32()}
}

// Greater is the method of the vectors for amd64.
func (x Int16x8) Greater(y Int16x8) Mask16x8 {
	return Mask16x8{x.v.Greater(y.v)}
}

// GreaterEqual is the method of the vectors for amd64.
func (x Int16x8) GreaterEqual(y Int16x8) Mask16x8 {
	return Mask16x8{x.v.GreaterEqual(y.v)}
}

// InterleaveHi is the method of the vectors for amd64.
func (x Int16x8) InterleaveHi(y Int16x8) Int16x8 {
	return Int16x8{x.v.InterleaveHi(y.v)}
}

// InterleaveLo is the method of the vectors for amd64.
func (x Int16x8) InterleaveLo(y Int16x8) Int16x8 {
	return Int16x8{x.v.InterleaveLo(y.v)}
}

// Less is the method of the vectors for amd64.
func (x Int16x8) Less(y Int16x8) Mask16x8 {
	return Mask16x8{x.v.Less(y.v)}
}

// Masked is the method of the vectors for amd64.
func (x Int16x8) Masked(mask Mask16x8) Int16x8 {
	return Int16x8{x.v.Masked(mask.v)}
}

// Max returns the larger elements. If a floating-point value is not a number, the result is the element of y.
func (x Int16x8) Max(y Int16x8) Int16x8 {
	return Int16x8{x.v.Max(y.v)}
}

// Min returns the smaller elements. If a floating-point value is not a number, the result is the element of y.
func (x Int16x8) Min(y Int16x8) Int16x8 {
	return Int16x8{x.v.Min(y.v)}
}

// Mul is the method of the vectors for amd64.
func (x Int16x8) Mul(y Int16x8) Int16x8 {
	return Int16x8{x.v.Mul(y.v)}
}

// MulHigh returns the upper 16 bits of the products.
func (x Int16x8) MulHigh(y Int16x8) Int16x8 {
	low, high := x.v.MulWidenLo(y.v), x.v.HiToLo().MulWidenLo(y.v.HiToLo())
	return Int16x8{low.ToBits().ReshapeToUint16s().ConcatOdd(high.ToBits().ReshapeToUint16s()).BitsToInt16()}
}

// MulSign multiplies x by the sign of y, which is -1, 0 or 1.
func (x Int16x8) MulSign(y Int16x8) Int16x8 {
	sign := y.v.ShiftAllRight(15)
	return Int16x8{x.v.Xor(sign).Sub(sign).AndNot(y.v.Equal(archsimd.Int16x8{}).ToInt16x8())}
}

// Neg is the method of the vectors for amd64.
func (x Int16x8) Neg() Int16x8 {
	return Int16x8{x.v.Neg()}
}

// Or is the method of the vectors for amd64.
func (x Int16x8) Or(y Int16x8) Int16x8 {
	return Int16x8{x.v.Or(y.v)}
}

// ShiftAllLeft is the method of the vectors for amd64.
func (x Int16x8) ShiftAllLeft(shift uint64) Int16x8 {
	return Int16x8{x.v.ShiftAllLeft(shift)}
}

// ShiftAllRight is the method of the vectors for amd64.
func (x Int16x8) ShiftAllRight(shift uint64) Int16x8 {
	return Int16x8{x.v.ShiftAllRight(shift)}
}

// Store is the method of the vectors for amd64.
func (x Int16x8) Store(s []int16) {
	x.v.Store(s)
}

// StoreArray is the method of the vectors for amd64.
func (x Int16x8) StoreArray(y *[8]int16) {
	x.v.StoreArray(y)
}

// Sub is the method of the vectors for amd64.
func (x Int16x8) Sub(y Int16x8) Int16x8 {
	return Int16x8{x.v.Sub(y.v)}
}

// SubSaturated is the method of the vectors for amd64.
func (x Int16x8) SubSaturated(y Int16x8) Int16x8 {
	return Int16x8{x.v.SubSaturated(y.v)}
}

// ToBits is the method of the vectors for amd64.
func (x Int16x8) ToBits() Uint16x8 {
	return Uint16x8{x.v.ToBits()}
}

// Add is the method of the vectors for amd64.
func (x Int32x4) Add(y Int32x4) Int32x4 {
	return Int32x4{x.v.Add(y.v)}
}

// AsInt16x8 is the method of the vectors for amd64.
func (x Int32x4) AsInt16x8() Int16x8 {
	return Int16x8{x.v.ToBits().ReshapeToUint16s().BitsToInt16()}
}

// AsUint64x2 is the method of the vectors for amd64.
func (x Int32x4) AsUint64x2() Uint64x2 {
	return Uint64x2{x.v.ToBits().ReshapeToUint64s()}
}

// AsUint8x16 is the method of the vectors for amd64.
func (x Int32x4) AsUint8x16() Uint8x16 {
	return Uint8x16{x.v.ToBits().ReshapeToUint8s()}
}

// ConcatAddPairs is the method of the vectors for amd64.
func (x Int32x4) ConcatAddPairs(y Int32x4) Int32x4 {
	return Int32x4{x.v.ConcatAddPairs(y.v)}
}

// ConcatPermuteScalars returns the elements a and b of x, and c and d of y. The indices from 4 (from 2 for 64 bits) select the elements of y.
func (x Int32x4) ConcatPermuteScalars(a, b, c, d uint8, y Int32x4) Int32x4 {
	return Int32x4{shuffle(x.v.ToBits(), y.v.ToBits(), uint16(a)<<12|uint16(b)<<8|uint16(c)<<4|uint16(d)).BitsToInt32()}
}

// ConvertToFloat32 is the method of the vectors for amd64.
func (x Int32x4) ConvertToFloat32() Float32x4 {
	return Float32x4{x.v.ConvertToFloat32()}
}

// ConvertToFloat64 is the method of the vectors for amd64.
func (x Int32x4) ConvertToFloat64() Float64x4 {
	return Float64x4{x.v.ExtendLo2ToInt64().ConvertToFloat64(), x.v.HiToLo().ExtendLo2ToInt64().ConvertToFloat64()}
}

// ExtendToInt64 is the method of the vectors for amd64.
func (x Int32x4) ExtendToInt64() Int64x4 {
	return Int64x4{x.v.ExtendLo2ToInt64(), x.v.HiToLo().ExtendLo2ToInt64()}
}

// GetElem is the method of the vectors for amd64.
func (x Int32x4) GetElem(index uint8) int32 {
	return x.v.GetElem(index)
}

// InterleaveHi is the method of the vectors for amd64.
func (x Int32x4) InterleaveHi(y Int32x4) Int32x4 {
	return Int32x4{x.v.InterleaveHi(y.v)}
}

// InterleaveLo is the method of the vectors for amd64.
func (x Int32x4) InterleaveLo(y Int32x4) Int32x4 {
	return Int32x4{x.v.InterleaveLo(y.v)}
}

// Max returns the larger elements. If a floating-point value is not a number, the result is the element of y.
func (x Int32x4) Max(y Int32x4) Int32x4 {
	return Int32x4{x.v.Max(y.v)}
}

// Mul is the method of the vectors for amd64.
func (x Int32x4) Mul(y Int32x4) Int32x4 {
	return Int32x4{x.v.Mul(y.v)}
}

// MulSign multiplies x by the sign of y, which is -1, 0 or 1.
func (x Int32x4) MulSign(y Int32x4) Int32x4 {
	sign := y.v.ShiftAllRight(31)
	return Int32x4{x.v.Xor(sign).Sub(sign).AndNot(y.v.Equal(archsimd.Int32x4{}).ToInt32x4())}
}

// MulWidenEven multiplies the elements with an even index. The products have two times the bits.
func (x Int32x4) MulWidenEven(y Int32x4) Int64x2 {
	return Int64x2{x.v.ConcatEven(x.v).MulWidenLo(y.v.ConcatEven(y.v))}
}

// Or is the method of the vectors for amd64.
func (x Int32x4) Or(y Int32x4) Int32x4 {
	return Int32x4{x.v.Or(y.v)}
}

// PermuteScalars returns the elements at the indices.
func (x Int32x4) PermuteScalars(a, b, c, d uint8) Int32x4 {
	return x.ConcatPermuteScalars(a, b, c, d, x)
}

// SaturateToInt16Concat is the method of the vectors for amd64.
func (x Int32x4) SaturateToInt16Concat(y Int32x4) Int16x8 {
	return Int16x8{joinLow(x.v.SaturateToInt16().ToBits().ReshapeToUint32s(), y.v.SaturateToInt16().ToBits().ReshapeToUint32s()).ReshapeToUint16s().BitsToInt16()}
}

// SaturateToUint16Concat is the method of the vectors for amd64.
func (x Int32x4) SaturateToUint16Concat(y Int32x4) Uint16x8 {
	return Uint16x8{joinLow(x.v.SaturateToUint16().ReshapeToUint32s(), y.v.SaturateToUint16().ReshapeToUint32s()).ReshapeToUint16s()}
}

// ShiftRight shifts each element to the right by the number of bits in the same element of shift.
func (x Int32x4) ShiftRight(shift Uint32x4) Int32x4 {
	return Int32x4{x.v.Shift(shift.v.BitsToInt32().Neg())}
}

// Store is the method of the vectors for amd64.
func (x Int32x4) Store(s []int32) {
	x.v.Store(s)
}

// StoreArray is the method of the vectors for amd64.
func (x Int32x4) StoreArray(y *[4]int32) {
	x.v.StoreArray(y)
}

// Sub is the method of the vectors for amd64.
func (x Int32x4) Sub(y Int32x4) Int32x4 {
	return Int32x4{x.v.Sub(y.v)}
}

// ToBits is the method of the vectors for amd64.
func (x Int32x4) ToBits() Uint32x4 {
	return Uint32x4{x.v.ToBits()}
}

// Xor is the method of the vectors for amd64.
func (x Int32x4) Xor(y Int32x4) Int32x4 {
	return Int32x4{x.v.Xor(y.v)}
}

// Add is the method of the vectors for amd64.
func (x Int64x2) Add(y Int64x2) Int64x2 {
	return Int64x2{x.v.Add(y.v)}
}

// AsInt16x8 is the method of the vectors for amd64.
func (x Int64x2) AsInt16x8() Int16x8 {
	return Int16x8{x.v.ToBits().ReshapeToUint16s().BitsToInt16()}
}

// GetElem is the method of the vectors for amd64.
func (x Int64x2) GetElem(index uint8) int64 {
	return x.v.GetElem(index)
}

// SetElem is the method of the vectors for amd64.
func (x Int64x2) SetElem(index uint8, y int64) Int64x2 {
	return Int64x2{x.v.SetElem(index, y)}
}

// Store is the method of the vectors for amd64.
func (x Int64x2) Store(s []int64) {
	x.v.Store(s)
}

// StoreArray is the method of the vectors for amd64.
func (x Int64x2) StoreArray(y *[2]int64) {
	x.v.StoreArray(y)
}

// ToBits is the method of the vectors for amd64.
func (x Int64x2) ToBits() Uint64x2 {
	return Uint64x2{x.v.ToBits()}
}

// ToInt8x16 is the method of the vectors for amd64.
func (x Mask8x16) ToInt8x16() Int8x16 {
	return Int8x16{x.v.ToInt8x16()}
}

// And is the method of the vectors for amd64.
func (x Mask16x8) And(y Mask16x8) Mask16x8 {
	return Mask16x8{x.v.And(y.v)}
}

// ToBits is the method of the vectors for amd64.
func (x Mask32x4) ToBits() uint8 {
	return uint8(x.v.ToInt32x4().ToBits().And(archsimd.LoadUint32x4Array(&laneBits)).ReduceSum())
}

// ToInt32x4 is the method of the vectors for amd64.
func (x Mask32x4) ToInt32x4() Int32x4 {
	return Int32x4{x.v.ToInt32x4()}
}

// Add is the method of the vectors for amd64.
func (x Uint8x16) Add(y Uint8x16) Uint8x16 {
	return Uint8x16{x.v.Add(y.v)}
}

// AddSaturated is the method of the vectors for amd64.
func (x Uint8x16) AddSaturated(y Uint8x16) Uint8x16 {
	return Uint8x16{x.v.AddSaturated(y.v)}
}

// And is the method of the vectors for amd64.
func (x Uint8x16) And(y Uint8x16) Uint8x16 {
	return Uint8x16{x.v.And(y.v)}
}

// AndNot is the method of the vectors for amd64.
func (x Uint8x16) AndNot(y Uint8x16) Uint8x16 {
	return Uint8x16{x.v.AndNot(y.v)}
}

// AsInt16x8 is the method of the vectors for amd64.
func (x Uint8x16) AsInt16x8() Int16x8 {
	return Int16x8{x.v.ReshapeToUint16s().BitsToInt16()}
}

// AsUint16x8 is the method of the vectors for amd64.
func (x Uint8x16) AsUint16x8() Uint16x8 {
	return Uint16x8{x.v.ReshapeToUint16s()}
}

// AsUint32x4 is the method of the vectors for amd64.
func (x Uint8x16) AsUint32x4() Uint32x4 {
	return Uint32x4{x.v.ReshapeToUint32s()}
}

// AsUint64x2 is the method of the vectors for amd64.
func (x Uint8x16) AsUint64x2() Uint64x2 {
	return Uint64x2{x.v.ReshapeToUint64s()}
}

// Average is the method of the vectors for amd64.
func (x Uint8x16) Average(y Uint8x16) Uint8x16 {
	return Uint8x16{x.v.Average(y.v)}
}

// BitsToInt8 is the method of the vectors for amd64.
func (x Uint8x16) BitsToInt8() Int8x16 {
	return Int8x16{x.v.BitsToInt8()}
}

// DotProductPairsSaturated multiplies the elements, adds the products of adjacent elements and limits the sums.
func (x Uint8x16) DotProductPairsSaturated(y Int8x16) Int16x8 {
	low := x.v.ExtendLo8ToUint16().BitsToInt16().Mul(y.v.ExtendLo8ToInt16())
	high := x.v.HiToLo().ExtendLo8ToUint16().BitsToInt16().Mul(y.v.HiToLo().ExtendLo8ToInt16())
	return Int16x8{low.ConcatEven(high).AddSaturated(low.ConcatOdd(high))}
}

// Equal is the method of the vectors for amd64.
func (x Uint8x16) Equal(y Uint8x16) Mask8x16 {
	return Mask8x16{x.v.Equal(y.v)}
}

// ExtendLo8ToUint16 is the method of the vectors for amd64.
func (x Uint8x16) ExtendLo8ToUint16() Uint16x8 {
	return Uint16x8{x.v.ExtendLo8ToUint16()}
}

// ExtendLo8ToUint32 is the method of the vectors for amd64.
func (x Uint8x16) ExtendLo8ToUint32() Uint32x8 {
	return Uint16x8{x.v.ExtendLo8ToUint16()}.ExtendToUint32()
}

// ExtendToUint16 is the method of the vectors for amd64.
func (x Uint8x16) ExtendToUint16() Uint16x16 {
	return Uint16x16{x.v.ExtendLo8ToUint16(), x.v.HiToLo().ExtendLo8ToUint16()}
}

// Max returns the larger elements. If a floating-point value is not a number, the result is the element of y.
func (x Uint8x16) Max(y Uint8x16) Uint8x16 {
	return Uint8x16{x.v.Max(y.v)}
}

// Min returns the smaller elements. If a floating-point value is not a number, the result is the element of y.
func (x Uint8x16) Min(y Uint8x16) Uint8x16 {
	return Uint8x16{x.v.Min(y.v)}
}

// Or is the method of the vectors for amd64.
func (x Uint8x16) Or(y Uint8x16) Uint8x16 {
	return Uint8x16{x.v.Or(y.v)}
}

// PermuteOrZero returns the bytes at the indices. A negative index gives zero, and the bits 4 to 6 have no effect.
func (x Uint8x16) PermuteOrZero(indices Int8x16) Uint8x16 {
	return Uint8x16{x.v.LookupOrZero(indices.v.ToBits().And(archsimd.BroadcastUint8x16(0x8F)))}
}

// ReshapeToUint16s is the method of the vectors for amd64.
func (x Uint8x16) ReshapeToUint16s() Uint16x8 {
	return Uint16x8{x.v.ReshapeToUint16s()}
}

// ReshapeToUint32s is the method of the vectors for amd64.
func (x Uint8x16) ReshapeToUint32s() Uint32x4 {
	return Uint32x4{x.v.ReshapeToUint32s()}
}

// ReshapeToUint64s is the method of the vectors for amd64.
func (x Uint8x16) ReshapeToUint64s() Uint64x2 {
	return Uint64x2{x.v.ReshapeToUint64s()}
}

// SetElem is the method of the vectors for amd64.
func (x Uint8x16) SetElem(index uint8, y uint8) Uint8x16 {
	return Uint8x16{x.v.SetElem(index, y)}
}

// Store is the method of the vectors for amd64.
func (x Uint8x16) Store(s []uint8) {
	x.v.Store(s)
}

// StoreArray is the method of the vectors for amd64.
func (x Uint8x16) StoreArray(y *[16]uint8) {
	x.v.StoreArray(y)
}

// Sub is the method of the vectors for amd64.
func (x Uint8x16) Sub(y Uint8x16) Uint8x16 {
	return Uint8x16{x.v.Sub(y.v)}
}

// SubSaturated is the method of the vectors for amd64.
func (x Uint8x16) SubSaturated(y Uint8x16) Uint8x16 {
	return Uint8x16{x.v.SubSaturated(y.v)}
}

// SumOf8AbsDiff adds the absolute differences of each group of 8 bytes.
func (x Uint8x16) SumOf8AbsDiff(y Uint8x16) Uint64x2 {
	difference := x.v.Max(y.v).Sub(x.v.Min(y.v))
	sums := difference.ExtendLo8ToUint16().ConcatAddPairs(difference.HiToLo().ExtendLo8ToUint16())
	sums = sums.ConcatAddPairs(sums)
	return Uint64x2{sums.ConcatAddPairs(sums).ExtendLo4ToUint32().ExtendLo2ToUint64()}
}

// Xor is the method of the vectors for amd64.
func (x Uint8x16) Xor(y Uint8x16) Uint8x16 {
	return Uint8x16{x.v.Xor(y.v)}
}

// Add is the method of the vectors for amd64.
func (x Uint16x8) Add(y Uint16x8) Uint16x8 {
	return Uint16x8{x.v.Add(y.v)}
}

// AddSaturated is the method of the vectors for amd64.
func (x Uint16x8) AddSaturated(y Uint16x8) Uint16x8 {
	return Uint16x8{x.v.AddSaturated(y.v)}
}

// AsInt8x16 is the method of the vectors for amd64.
func (x Uint16x8) AsInt8x16() Int8x16 {
	return Int8x16{x.v.ReshapeToUint8s().BitsToInt8()}
}

// AsUint32x4 is the method of the vectors for amd64.
func (x Uint16x8) AsUint32x4() Uint32x4 {
	return Uint32x4{x.v.ReshapeToUint32s()}
}

// AsUint64x2 is the method of the vectors for amd64.
func (x Uint16x8) AsUint64x2() Uint64x2 {
	return Uint64x2{x.v.ReshapeToUint64s()}
}

// AsUint8x16 is the method of the vectors for amd64.
func (x Uint16x8) AsUint8x16() Uint8x16 {
	return Uint8x16{x.v.ReshapeToUint8s()}
}

// BitsToInt16 is the method of the vectors for amd64.
func (x Uint16x8) BitsToInt16() Int16x8 {
	return Int16x8{x.v.BitsToInt16()}
}

// ExtendToUint32 is the method of the vectors for amd64.
func (x Uint16x8) ExtendToUint32() Uint32x8 {
	return Uint32x8{x.v.ExtendLo4ToUint32(), x.v.HiToLo().ExtendLo4ToUint32()}
}

// GetElem is the method of the vectors for amd64.
func (x Uint16x8) GetElem(index uint8) uint16 {
	return x.v.GetElem(index)
}

// InterleaveHi is the method of the vectors for amd64.
func (x Uint16x8) InterleaveHi(y Uint16x8) Uint16x8 {
	return Uint16x8{x.v.InterleaveHi(y.v)}
}

// InterleaveLo is the method of the vectors for amd64.
func (x Uint16x8) InterleaveLo(y Uint16x8) Uint16x8 {
	return Uint16x8{x.v.InterleaveLo(y.v)}
}

// Max returns the larger elements. If a floating-point value is not a number, the result is the element of y.
func (x Uint16x8) Max(y Uint16x8) Uint16x8 {
	return Uint16x8{x.v.Max(y.v)}
}

// Min returns the smaller elements. If a floating-point value is not a number, the result is the element of y.
func (x Uint16x8) Min(y Uint16x8) Uint16x8 {
	return Uint16x8{x.v.Min(y.v)}
}

// Mul is the method of the vectors for amd64.
func (x Uint16x8) Mul(y Uint16x8) Uint16x8 {
	return Uint16x8{x.v.Mul(y.v)}
}

// MulHigh returns the upper 16 bits of the products.
func (x Uint16x8) MulHigh(y Uint16x8) Uint16x8 {
	low, high := x.v.MulWidenLo(y.v), x.v.HiToLo().MulWidenLo(y.v.HiToLo())
	return Uint16x8{low.ReshapeToUint16s().ConcatOdd(high.ReshapeToUint16s())}
}

// ReshapeToUint32s is the method of the vectors for amd64.
func (x Uint16x8) ReshapeToUint32s() Uint32x4 {
	return Uint32x4{x.v.ReshapeToUint32s()}
}

// ReshapeToUint64s is the method of the vectors for amd64.
func (x Uint16x8) ReshapeToUint64s() Uint64x2 {
	return Uint64x2{x.v.ReshapeToUint64s()}
}

// ReshapeToUint8s is the method of the vectors for amd64.
func (x Uint16x8) ReshapeToUint8s() Uint8x16 {
	return Uint8x16{x.v.ReshapeToUint8s()}
}

// SetElem is the method of the vectors for amd64.
func (x Uint16x8) SetElem(index uint8, y uint16) Uint16x8 {
	return Uint16x8{x.v.SetElem(index, y)}
}

// ShiftAllRight is the method of the vectors for amd64.
func (x Uint16x8) ShiftAllRight(shift uint64) Uint16x8 {
	return Uint16x8{x.v.ShiftAllRight(shift)}
}

// Store is the method of the vectors for amd64.
func (x Uint16x8) Store(s []uint16) {
	x.v.Store(s)
}

// StoreArray is the method of the vectors for amd64.
func (x Uint16x8) StoreArray(y *[8]uint16) {
	x.v.StoreArray(y)
}

// SubSaturated is the method of the vectors for amd64.
func (x Uint16x8) SubSaturated(y Uint16x8) Uint16x8 {
	return Uint16x8{x.v.SubSaturated(y.v)}
}

// And is the method of the vectors for amd64.
func (x Uint32x4) And(y Uint32x4) Uint32x4 {
	return Uint32x4{x.v.And(y.v)}
}

// AndNot is the method of the vectors for amd64.
func (x Uint32x4) AndNot(y Uint32x4) Uint32x4 {
	return Uint32x4{x.v.AndNot(y.v)}
}

// AsUint16x8 is the method of the vectors for amd64.
func (x Uint32x4) AsUint16x8() Uint16x8 {
	return Uint16x8{x.v.ReshapeToUint16s()}
}

// AsUint64x2 is the method of the vectors for amd64.
func (x Uint32x4) AsUint64x2() Uint64x2 {
	return Uint64x2{x.v.ReshapeToUint64s()}
}

// AsUint8x16 is the method of the vectors for amd64.
func (x Uint32x4) AsUint8x16() Uint8x16 {
	return Uint8x16{x.v.ReshapeToUint8s()}
}

// BitsToInt32 is the method of the vectors for amd64.
func (x Uint32x4) BitsToInt32() Int32x4 {
	return Int32x4{x.v.BitsToInt32()}
}

// ConcatPermuteScalars returns the elements a and b of x, and c and d of y. The indices from 4 (from 2 for 64 bits) select the elements of y.
func (x Uint32x4) ConcatPermuteScalars(a, b, c, d uint8, y Uint32x4) Uint32x4 {
	return Uint32x4{shuffle(x.v, y.v, uint16(a)<<12|uint16(b)<<8|uint16(c)<<4|uint16(d))}
}

// Equal is the method of the vectors for amd64.
func (x Uint32x4) Equal(y Uint32x4) Mask32x4 {
	return Mask32x4{x.v.Equal(y.v)}
}

// GetElem is the method of the vectors for amd64.
func (x Uint32x4) GetElem(index uint8) uint32 {
	return x.v.GetElem(index)
}

// InterleaveHi is the method of the vectors for amd64.
func (x Uint32x4) InterleaveHi(y Uint32x4) Uint32x4 {
	return Uint32x4{x.v.InterleaveHi(y.v)}
}

// InterleaveLo is the method of the vectors for amd64.
func (x Uint32x4) InterleaveLo(y Uint32x4) Uint32x4 {
	return Uint32x4{x.v.InterleaveLo(y.v)}
}

// MulWidenEven multiplies the elements with an even index. The products have two times the bits.
func (x Uint32x4) MulWidenEven(y Uint32x4) Uint64x2 {
	return Uint64x2{x.v.ConcatEven(x.v).MulWidenLo(y.v.ConcatEven(y.v))}
}

// Or is the method of the vectors for amd64.
func (x Uint32x4) Or(y Uint32x4) Uint32x4 {
	return Uint32x4{x.v.Or(y.v)}
}

// PermuteScalars returns the elements at the indices.
func (x Uint32x4) PermuteScalars(a, b, c, d uint8) Uint32x4 {
	return x.ConcatPermuteScalars(a, b, c, d, x)
}

// ReshapeToUint16s is the method of the vectors for amd64.
func (x Uint32x4) ReshapeToUint16s() Uint16x8 {
	return Uint16x8{x.v.ReshapeToUint16s()}
}

// ReshapeToUint64s is the method of the vectors for amd64.
func (x Uint32x4) ReshapeToUint64s() Uint64x2 {
	return Uint64x2{x.v.ReshapeToUint64s()}
}

// ReshapeToUint8s is the method of the vectors for amd64.
func (x Uint32x4) ReshapeToUint8s() Uint8x16 {
	return Uint8x16{x.v.ReshapeToUint8s()}
}

// SetElem is the method of the vectors for amd64.
func (x Uint32x4) SetElem(index uint8, y uint32) Uint32x4 {
	return Uint32x4{x.v.SetElem(index, y)}
}

// Store is the method of the vectors for amd64.
func (x Uint32x4) Store(s []uint32) {
	x.v.Store(s)
}

// StoreArray is the method of the vectors for amd64.
func (x Uint32x4) StoreArray(y *[4]uint32) {
	x.v.StoreArray(y)
}

// Xor is the method of the vectors for amd64.
func (x Uint32x4) Xor(y Uint32x4) Uint32x4 {
	return Uint32x4{x.v.Xor(y.v)}
}

// Add is the method of the vectors for amd64.
func (x Uint64x2) Add(y Uint64x2) Uint64x2 {
	return Uint64x2{x.v.Add(y.v)}
}

// AsInt32x4 is the method of the vectors for amd64.
func (x Uint64x2) AsInt32x4() Int32x4 {
	return Int32x4{x.v.ReshapeToUint32s().BitsToInt32()}
}

// AsUint16x8 is the method of the vectors for amd64.
func (x Uint64x2) AsUint16x8() Uint16x8 {
	return Uint16x8{x.v.ReshapeToUint16s()}
}

// AsUint32x4 is the method of the vectors for amd64.
func (x Uint64x2) AsUint32x4() Uint32x4 {
	return Uint32x4{x.v.ReshapeToUint32s()}
}

// AsUint8x16 is the method of the vectors for amd64.
func (x Uint64x2) AsUint8x16() Uint8x16 {
	return Uint8x16{x.v.ReshapeToUint8s()}
}

// BitsToInt64 is the method of the vectors for amd64.
func (x Uint64x2) BitsToInt64() Int64x2 {
	return Int64x2{x.v.BitsToInt64()}
}

// GetElem is the method of the vectors for amd64.
func (x Uint64x2) GetElem(index uint8) uint64 {
	return x.v.GetElem(index)
}

// InterleaveHi is the method of the vectors for amd64.
func (x Uint64x2) InterleaveHi(y Uint64x2) Uint64x2 {
	return Uint64x2{x.v.InterleaveHi(y.v)}
}

// InterleaveLo is the method of the vectors for amd64.
func (x Uint64x2) InterleaveLo(y Uint64x2) Uint64x2 {
	return Uint64x2{x.v.InterleaveLo(y.v)}
}

// ReshapeToUint16s is the method of the vectors for amd64.
func (x Uint64x2) ReshapeToUint16s() Uint16x8 {
	return Uint16x8{x.v.ReshapeToUint16s()}
}

// ReshapeToUint32s is the method of the vectors for amd64.
func (x Uint64x2) ReshapeToUint32s() Uint32x4 {
	return Uint32x4{x.v.ReshapeToUint32s()}
}

// ReshapeToUint8s is the method of the vectors for amd64.
func (x Uint64x2) ReshapeToUint8s() Uint8x16 {
	return Uint8x16{x.v.ReshapeToUint8s()}
}

// SetElem is the method of the vectors for amd64.
func (x Uint64x2) SetElem(index uint8, y uint64) Uint64x2 {
	return Uint64x2{x.v.SetElem(index, y)}
}

// Store is the method of the vectors for amd64.
func (x Uint64x2) Store(s []uint64) {
	x.v.Store(s)
}

// StoreArray is the method of the vectors for amd64.
func (x Uint64x2) StoreArray(y *[2]uint64) {
	x.v.StoreArray(y)
}

// Abs is the method of the vectors for amd64.
func (x Float32x8) Abs() Float32x8 {
	return Float32x8{x.lo.Abs(), x.hi.Abs()}
}

// Add is the method of the vectors for amd64.
func (x Float32x8) Add(y Float32x8) Float32x8 {
	return Float32x8{x.lo.Add(y.lo), x.hi.Add(y.hi)}
}

// AddOddSubEven adds the odd elements and subtracts the even elements.
func (x Float32x8) AddOddSubEven(y Float32x8) Float32x8 {
	return Float32x8{Float32x4{x.lo}.AddOddSubEven(Float32x4{y.lo}).v, Float32x4{x.hi}.AddOddSubEven(Float32x4{y.hi}).v}
}

// AsInt32x8 is the method of the vectors for amd64.
func (x Float32x8) AsInt32x8() Int32x8 {
	return Int32x8{x.lo.ToBits().BitsToInt32(), x.hi.ToBits().BitsToInt32()}
}

// AsUint32x8 is the method of the vectors for amd64.
func (x Float32x8) AsUint32x8() Uint32x8 {
	return Uint32x8{x.lo.ToBits(), x.hi.ToBits()}
}

// ConcatAddPairsGrouped is the method of the vectors for amd64.
func (x Float32x8) ConcatAddPairsGrouped(y Float32x8) Float32x8 {
	return Float32x8{x.lo.ConcatAddPairs(y.lo), x.hi.ConcatAddPairs(y.hi)}
}

// ConcatPermute128Scalars returns two halves. The indices 0 and 1 select the halves of x, and 2 and 3 the halves of y.
func (x Float32x8) ConcatPermute128Scalars(lo, hi uint8, y Float32x8) Float32x8 {
	halves := func(i uint8) archsimd.Float32x4 {
		switch i {
		case 0:
			return x.lo
		case 1:
			return x.hi
		case 2:
			return y.lo
		}
		return y.hi
	}
	return Float32x8{halves(lo), halves(hi)}
}

// ConcatPermuteScalarsGrouped is the method ConcatPermuteScalars for each half.
func (x Float32x8) ConcatPermuteScalarsGrouped(a, b, c, d uint8, y Float32x8) Float32x8 {
	order := uint16(a)<<12 | uint16(b)<<8 | uint16(c)<<4 | uint16(d)
	return Float32x8{shuffle(x.lo.ToBits(), y.lo.ToBits(), order).BitsToFloat32(), shuffle(x.hi.ToBits(), y.hi.ToBits(), order).BitsToFloat32()}
}

// ConvertToInt32 is the method of the vectors for amd64.
func (x Float32x8) ConvertToInt32() Int32x8 {
	return Int32x8{Float32x4{x.lo}.ConvertToInt32().v, Float32x4{x.hi}.ConvertToInt32().v}
}

// Div is the method of the vectors for amd64.
func (x Float32x8) Div(y Float32x8) Float32x8 {
	return Float32x8{x.lo.Div(y.lo), x.hi.Div(y.hi)}
}

// Equal is the method of the vectors for amd64.
func (x Float32x8) Equal(y Float32x8) Mask32x8 {
	return Mask32x8{x.lo.Equal(y.lo), x.hi.Equal(y.hi)}
}

// GetHi returns the upper half.
func (x Float32x8) GetHi() Float32x4 {
	return Float32x4{x.hi}
}

// GetLo returns the lower half.
func (x Float32x8) GetLo() Float32x4 {
	return Float32x4{x.lo}
}

// Greater is the method of the vectors for amd64.
func (x Float32x8) Greater(y Float32x8) Mask32x8 {
	return Mask32x8{x.lo.Greater(y.lo), x.hi.Greater(y.hi)}
}

// GreaterEqual is the method of the vectors for amd64.
func (x Float32x8) GreaterEqual(y Float32x8) Mask32x8 {
	return Mask32x8{x.lo.GreaterEqual(y.lo), x.hi.GreaterEqual(y.hi)}
}

// IfElse is the method of the vectors for amd64.
func (x Float32x8) IfElse(mask Mask32x8, y Float32x8) Float32x8 {
	return Float32x8{x.lo.IfElse(mask.lo, y.lo), x.hi.IfElse(mask.hi, y.hi)}
}

// Less is the method of the vectors for amd64.
func (x Float32x8) Less(y Float32x8) Mask32x8 {
	return Mask32x8{x.lo.Less(y.lo), x.hi.Less(y.hi)}
}

// Masked is the method of the vectors for amd64.
func (x Float32x8) Masked(mask Mask32x8) Float32x8 {
	return Float32x8{x.lo.Masked(mask.lo), x.hi.Masked(mask.hi)}
}

// Max returns the larger elements. If a floating-point value is not a number, the result is the element of y.
func (x Float32x8) Max(y Float32x8) Float32x8 {
	return Float32x8{x.lo.IfElse(x.lo.Greater(y.lo), y.lo), x.hi.IfElse(x.hi.Greater(y.hi), y.hi)}
}

// Min returns the smaller elements. If a floating-point value is not a number, the result is the element of y.
func (x Float32x8) Min(y Float32x8) Float32x8 {
	return Float32x8{x.lo.IfElse(x.lo.Less(y.lo), y.lo), x.hi.IfElse(x.hi.Less(y.hi), y.hi)}
}

// Mul is the method of the vectors for amd64.
func (x Float32x8) Mul(y Float32x8) Float32x8 {
	return Float32x8{x.lo.Mul(y.lo), x.hi.Mul(y.hi)}
}

// MulAdd is the method of the vectors for amd64.
func (x Float32x8) MulAdd(y, z Float32x8) Float32x8 {
	return Float32x8{x.lo.MulAdd(y.lo, z.lo), x.hi.MulAdd(y.hi, z.hi)}
}

// Permute returns the elements at the indices. They can come from both halves.
func (x Float32x8) Permute(indices Uint32x8) Float32x8 {
	low, high := permute(x.lo.ToBits(), x.hi.ToBits(), indices)
	return Float32x8{low.BitsToFloat32(), high.BitsToFloat32()}
}

// Round is the method of the vectors for amd64.
func (x Float32x8) Round() Float32x8 {
	return Float32x8{x.lo.Round(), x.hi.Round()}
}

// SetHi replaces the upper half.
func (x Float32x8) SetHi(y Float32x4) Float32x8 {
	return Float32x8{x.lo, y.v}
}

// SetLo replaces the lower half.
func (x Float32x8) SetLo(y Float32x4) Float32x8 {
	return Float32x8{y.v, x.hi}
}

// Sqrt is the method of the vectors for amd64.
func (x Float32x8) Sqrt() Float32x8 {
	return Float32x8{x.lo.Sqrt(), x.hi.Sqrt()}
}

// Store is the method of the vectors for amd64.
func (x Float32x8) Store(s []float32) {
	s = s[:8]
	x.lo.Store(s)
	x.hi.Store(s[4:])
}

// StoreArray is the method of the vectors for amd64.
func (x Float32x8) StoreArray(y *[8]float32) {
	x.lo.Store(y[:])
	x.hi.Store(y[4:])
}

// StorePart is the method of the vectors for amd64.
func (x Float32x8) StorePart(s []float32) int {
	if len(s) >= 8 {
		x.Store(s)
		return 8
	}
	var all [8]float32
	x.StoreArray(&all)
	return copy(s, all[:])
}

// Sub is the method of the vectors for amd64.
func (x Float32x8) Sub(y Float32x8) Float32x8 {
	return Float32x8{x.lo.Sub(y.lo), x.hi.Sub(y.hi)}
}

// ToBits is the method of the vectors for amd64.
func (x Float32x8) ToBits() Uint32x8 {
	return Uint32x8{x.lo.ToBits(), x.hi.ToBits()}
}

// Add is the method of the vectors for amd64.
func (x Float64x4) Add(y Float64x4) Float64x4 {
	return Float64x4{x.lo.Add(y.lo), x.hi.Add(y.hi)}
}

// ConcatAddPairsGrouped is the method of the vectors for amd64.
func (x Float64x4) ConcatAddPairsGrouped(y Float64x4) Float64x4 {
	return Float64x4{x.lo.ConcatAddPairs(y.lo), x.hi.ConcatAddPairs(y.hi)}
}

// ConvertToFloat32 is the method of the vectors for amd64.
func (x Float64x4) ConvertToFloat32() Float32x4 {
	return Float32x4{joinLow(x.lo.ConvertToFloat32().ToBits(), x.hi.ConvertToFloat32().ToBits()).BitsToFloat32()}
}

// ConvertToInt32 is the method of the vectors for amd64.
func (x Float64x4) ConvertToInt32() Int32x4 {
	return Int32x4{joinLow(x.lo.ConvertToInt64().SaturateToInt32().ToBits(), x.hi.ConvertToInt64().SaturateToInt32().ToBits()).BitsToInt32()}
}

// Floor is the method of the vectors for amd64.
func (x Float64x4) Floor() Float64x4 {
	return Float64x4{x.lo.Floor(), x.hi.Floor()}
}

// GetHi returns the upper half.
func (x Float64x4) GetHi() Float64x2 {
	return Float64x2{x.hi}
}

// GetLo returns the lower half.
func (x Float64x4) GetLo() Float64x2 {
	return Float64x2{x.lo}
}

// Max returns the larger elements. If a floating-point value is not a number, the result is the element of y.
func (x Float64x4) Max(y Float64x4) Float64x4 {
	return Float64x4{x.lo.IfElse(x.lo.Greater(y.lo), y.lo), x.hi.IfElse(x.hi.Greater(y.hi), y.hi)}
}

// Min returns the smaller elements. If a floating-point value is not a number, the result is the element of y.
func (x Float64x4) Min(y Float64x4) Float64x4 {
	return Float64x4{x.lo.IfElse(x.lo.Less(y.lo), y.lo), x.hi.IfElse(x.hi.Less(y.hi), y.hi)}
}

// Mul is the method of the vectors for amd64.
func (x Float64x4) Mul(y Float64x4) Float64x4 {
	return Float64x4{x.lo.Mul(y.lo), x.hi.Mul(y.hi)}
}

// MulAdd is the method of the vectors for amd64.
func (x Float64x4) MulAdd(y, z Float64x4) Float64x4 {
	return Float64x4{x.lo.MulAdd(y.lo, z.lo), x.hi.MulAdd(y.hi, z.hi)}
}

// Sqrt is the method of the vectors for amd64.
func (x Float64x4) Sqrt() Float64x4 {
	return Float64x4{x.lo.Sqrt(), x.hi.Sqrt()}
}

// Store is the method of the vectors for amd64.
func (x Float64x4) Store(s []float64) {
	s = s[:4]
	x.lo.Store(s)
	x.hi.Store(s[2:])
}

// StoreArray is the method of the vectors for amd64.
func (x Float64x4) StoreArray(y *[4]float64) {
	x.lo.Store(y[:])
	x.hi.Store(y[2:])
}

// StorePart is the method of the vectors for amd64.
func (x Float64x4) StorePart(s []float64) int {
	if len(s) >= 4 {
		x.Store(s)
		return 4
	}
	var all [4]float64
	x.StoreArray(&all)
	return copy(s, all[:])
}

// Sub is the method of the vectors for amd64.
func (x Float64x4) Sub(y Float64x4) Float64x4 {
	return Float64x4{x.lo.Sub(y.lo), x.hi.Sub(y.hi)}
}

// ToBits is the method of the vectors for amd64.
func (x Float64x4) ToBits() Uint64x4 {
	return Uint64x4{x.lo.ToBits(), x.hi.ToBits()}
}

// Add is the method of the vectors for amd64.
func (x Int8x32) Add(y Int8x32) Int8x32 {
	return Int8x32{x.lo.Add(y.lo), x.hi.Add(y.hi)}
}

// AddSaturated is the method of the vectors for amd64.
func (x Int8x32) AddSaturated(y Int8x32) Int8x32 {
	return Int8x32{x.lo.AddSaturated(y.lo), x.hi.AddSaturated(y.hi)}
}

// Store is the method of the vectors for amd64.
func (x Int8x32) Store(s []int8) {
	s = s[:32]
	x.lo.Store(s)
	x.hi.Store(s[16:])
}

// StoreArray is the method of the vectors for amd64.
func (x Int8x32) StoreArray(y *[32]int8) {
	x.lo.Store(y[:])
	x.hi.Store(y[16:])
}

// SubSaturated is the method of the vectors for amd64.
func (x Int8x32) SubSaturated(y Int8x32) Int8x32 {
	return Int8x32{x.lo.SubSaturated(y.lo), x.hi.SubSaturated(y.hi)}
}

// ToBits is the method of the vectors for amd64.
func (x Int8x32) ToBits() Uint8x32 {
	return Uint8x32{x.lo.ToBits(), x.hi.ToBits()}
}

// Abs is the method of the vectors for amd64.
func (x Int16x16) Abs() Int16x16 {
	return Int16x16{x.lo.Abs(), x.hi.Abs()}
}

// Add is the method of the vectors for amd64.
func (x Int16x16) Add(y Int16x16) Int16x16 {
	return Int16x16{x.lo.Add(y.lo), x.hi.Add(y.hi)}
}

// AddSaturated is the method of the vectors for amd64.
func (x Int16x16) AddSaturated(y Int16x16) Int16x16 {
	return Int16x16{x.lo.AddSaturated(y.lo), x.hi.AddSaturated(y.hi)}
}

// And is the method of the vectors for amd64.
func (x Int16x16) And(y Int16x16) Int16x16 {
	return Int16x16{x.lo.And(y.lo), x.hi.And(y.hi)}
}

// AndNot is the method of the vectors for amd64.
func (x Int16x16) AndNot(y Int16x16) Int16x16 {
	return Int16x16{x.lo.AndNot(y.lo), x.hi.AndNot(y.hi)}
}

// AsInt32x8 is the method of the vectors for amd64.
func (x Int16x16) AsInt32x8() Int32x8 {
	return Int32x8{x.lo.ToBits().ReshapeToUint32s().BitsToInt32(), x.hi.ToBits().ReshapeToUint32s().BitsToInt32()}
}

// AsInt64x4 is the method of the vectors for amd64.
func (x Int16x16) AsInt64x4() Int64x4 {
	return Int64x4{x.lo.ToBits().ReshapeToUint64s().BitsToInt64(), x.hi.ToBits().ReshapeToUint64s().BitsToInt64()}
}

// AsInt8x32 is the method of the vectors for amd64.
func (x Int16x16) AsInt8x32() Int8x32 {
	return Int8x32{x.lo.ToBits().ReshapeToUint8s().BitsToInt8(), x.hi.ToBits().ReshapeToUint8s().BitsToInt8()}
}

// AsUint16x16 is the method of the vectors for amd64.
func (x Int16x16) AsUint16x16() Uint16x16 {
	return Uint16x16{x.lo.ToBits(), x.hi.ToBits()}
}

// AsUint32x8 is the method of the vectors for amd64.
func (x Int16x16) AsUint32x8() Uint32x8 {
	return Uint32x8{x.lo.ToBits().ReshapeToUint32s(), x.hi.ToBits().ReshapeToUint32s()}
}

// AsUint8x32 is the method of the vectors for amd64.
func (x Int16x16) AsUint8x32() Uint8x32 {
	return Uint8x32{x.lo.ToBits().ReshapeToUint8s(), x.hi.ToBits().ReshapeToUint8s()}
}

// DotProductPairs multiplies the elements and adds the products of adjacent elements.
func (x Int16x16) DotProductPairs(y Int16x16) Int32x8 {
	return Int32x8{Int16x8{x.lo}.DotProductPairs(Int16x8{y.lo}).v, Int16x8{x.hi}.DotProductPairs(Int16x8{y.hi}).v}
}

// Equal is the method of the vectors for amd64.
func (x Int16x16) Equal(y Int16x16) Mask16x16 {
	return Mask16x16{x.lo.Equal(y.lo), x.hi.Equal(y.hi)}
}

// GetHi returns the upper half.
func (x Int16x16) GetHi() Int16x8 {
	return Int16x8{x.hi}
}

// GetLo returns the lower half.
func (x Int16x16) GetLo() Int16x8 {
	return Int16x8{x.lo}
}

// Greater is the method of the vectors for amd64.
func (x Int16x16) Greater(y Int16x16) Mask16x16 {
	return Mask16x16{x.lo.Greater(y.lo), x.hi.Greater(y.hi)}
}

// GreaterEqual is the method of the vectors for amd64.
func (x Int16x16) GreaterEqual(y Int16x16) Mask16x16 {
	return Mask16x16{x.lo.GreaterEqual(y.lo), x.hi.GreaterEqual(y.hi)}
}

// IfElse is the method of the vectors for amd64.
func (x Int16x16) IfElse(mask Mask16x16, y Int16x16) Int16x16 {
	return Int16x16{x.lo.IfElse(mask.lo, y.lo), x.hi.IfElse(mask.hi, y.hi)}
}

// InterleaveHiGrouped is the method of the vectors for amd64.
func (x Int16x16) InterleaveHiGrouped(y Int16x16) Int16x16 {
	return Int16x16{x.lo.InterleaveHi(y.lo), x.hi.InterleaveHi(y.hi)}
}

// InterleaveLoGrouped is the method of the vectors for amd64.
func (x Int16x16) InterleaveLoGrouped(y Int16x16) Int16x16 {
	return Int16x16{x.lo.InterleaveLo(y.lo), x.hi.InterleaveLo(y.hi)}
}

// IsZero tells if all bits are zero.
func (x Int16x16) IsZero() bool {
	return x.lo.Or(x.hi).ToBits().ReshapeToUint32s().ReduceMax() == 0
}

// Less is the method of the vectors for amd64.
func (x Int16x16) Less(y Int16x16) Mask16x16 {
	return Mask16x16{x.lo.Less(y.lo), x.hi.Less(y.hi)}
}

// Masked is the method of the vectors for amd64.
func (x Int16x16) Masked(mask Mask16x16) Int16x16 {
	return Int16x16{x.lo.Masked(mask.lo), x.hi.Masked(mask.hi)}
}

// Max returns the larger elements. If a floating-point value is not a number, the result is the element of y.
func (x Int16x16) Max(y Int16x16) Int16x16 {
	return Int16x16{x.lo.Max(y.lo), x.hi.Max(y.hi)}
}

// Min returns the smaller elements. If a floating-point value is not a number, the result is the element of y.
func (x Int16x16) Min(y Int16x16) Int16x16 {
	return Int16x16{x.lo.Min(y.lo), x.hi.Min(y.hi)}
}

// Mul is the method of the vectors for amd64.
func (x Int16x16) Mul(y Int16x16) Int16x16 {
	return Int16x16{x.lo.Mul(y.lo), x.hi.Mul(y.hi)}
}

// MulHigh returns the upper 16 bits of the products.
func (x Int16x16) MulHigh(y Int16x16) Int16x16 {
	return Int16x16{Int16x8{x.lo}.MulHigh(Int16x8{y.lo}).v, Int16x8{x.hi}.MulHigh(Int16x8{y.hi}).v}
}

// MulSign multiplies x by the sign of y, which is -1, 0 or 1.
func (x Int16x16) MulSign(y Int16x16) Int16x16 {
	return Int16x16{Int16x8{x.lo}.MulSign(Int16x8{y.lo}).v, Int16x8{x.hi}.MulSign(Int16x8{y.hi}).v}
}

// Neg is the method of the vectors for amd64.
func (x Int16x16) Neg() Int16x16 {
	return Int16x16{x.lo.Neg(), x.hi.Neg()}
}

// Or is the method of the vectors for amd64.
func (x Int16x16) Or(y Int16x16) Int16x16 {
	return Int16x16{x.lo.Or(y.lo), x.hi.Or(y.hi)}
}

// SetHi replaces the upper half.
func (x Int16x16) SetHi(y Int16x8) Int16x16 {
	return Int16x16{x.lo, y.v}
}

// SetLo replaces the lower half.
func (x Int16x16) SetLo(y Int16x8) Int16x16 {
	return Int16x16{y.v, x.hi}
}

// ShiftAllLeft is the method of the vectors for amd64.
func (x Int16x16) ShiftAllLeft(shift uint64) Int16x16 {
	return Int16x16{x.lo.ShiftAllLeft(shift), x.hi.ShiftAllLeft(shift)}
}

// ShiftAllRight is the method of the vectors for amd64.
func (x Int16x16) ShiftAllRight(shift uint64) Int16x16 {
	return Int16x16{x.lo.ShiftAllRight(shift), x.hi.ShiftAllRight(shift)}
}

// Store is the method of the vectors for amd64.
func (x Int16x16) Store(s []int16) {
	s = s[:16]
	x.lo.Store(s)
	x.hi.Store(s[8:])
}

// StoreArray is the method of the vectors for amd64.
func (x Int16x16) StoreArray(y *[16]int16) {
	x.lo.Store(y[:])
	x.hi.Store(y[8:])
}

// Sub is the method of the vectors for amd64.
func (x Int16x16) Sub(y Int16x16) Int16x16 {
	return Int16x16{x.lo.Sub(y.lo), x.hi.Sub(y.hi)}
}

// SubSaturated is the method of the vectors for amd64.
func (x Int16x16) SubSaturated(y Int16x16) Int16x16 {
	return Int16x16{x.lo.SubSaturated(y.lo), x.hi.SubSaturated(y.hi)}
}

// ToBits is the method of the vectors for amd64.
func (x Int16x16) ToBits() Uint16x16 {
	return Uint16x16{x.lo.ToBits(), x.hi.ToBits()}
}

// Xor is the method of the vectors for amd64.
func (x Int16x16) Xor(y Int16x16) Int16x16 {
	return Int16x16{x.lo.Xor(y.lo), x.hi.Xor(y.hi)}
}

// Abs is the method of the vectors for amd64.
func (x Int32x8) Abs() Int32x8 {
	return Int32x8{x.lo.Abs(), x.hi.Abs()}
}

// Add is the method of the vectors for amd64.
func (x Int32x8) Add(y Int32x8) Int32x8 {
	return Int32x8{x.lo.Add(y.lo), x.hi.Add(y.hi)}
}

// And is the method of the vectors for amd64.
func (x Int32x8) And(y Int32x8) Int32x8 {
	return Int32x8{x.lo.And(y.lo), x.hi.And(y.hi)}
}

// AndNot is the method of the vectors for amd64.
func (x Int32x8) AndNot(y Int32x8) Int32x8 {
	return Int32x8{x.lo.AndNot(y.lo), x.hi.AndNot(y.hi)}
}

// AsFloat32x8 is the method of the vectors for amd64.
func (x Int32x8) AsFloat32x8() Float32x8 {
	return Float32x8{x.lo.ToBits().BitsToFloat32(), x.hi.ToBits().BitsToFloat32()}
}

// AsInt16x16 is the method of the vectors for amd64.
func (x Int32x8) AsInt16x16() Int16x16 {
	return Int16x16{x.lo.ToBits().ReshapeToUint16s().BitsToInt16(), x.hi.ToBits().ReshapeToUint16s().BitsToInt16()}
}

// AsInt64x4 is the method of the vectors for amd64.
func (x Int32x8) AsInt64x4() Int64x4 {
	return Int64x4{x.lo.ToBits().ReshapeToUint64s().BitsToInt64(), x.hi.ToBits().ReshapeToUint64s().BitsToInt64()}
}

// AsUint32x8 is the method of the vectors for amd64.
func (x Int32x8) AsUint32x8() Uint32x8 {
	return Uint32x8{x.lo.ToBits(), x.hi.ToBits()}
}

// AsUint64x4 is the method of the vectors for amd64.
func (x Int32x8) AsUint64x4() Uint64x4 {
	return Uint64x4{x.lo.ToBits().ReshapeToUint64s(), x.hi.ToBits().ReshapeToUint64s()}
}

// AsUint8x32 is the method of the vectors for amd64.
func (x Int32x8) AsUint8x32() Uint8x32 {
	return Uint8x32{x.lo.ToBits().ReshapeToUint8s(), x.hi.ToBits().ReshapeToUint8s()}
}

// ConcatAddPairsGrouped is the method of the vectors for amd64.
func (x Int32x8) ConcatAddPairsGrouped(y Int32x8) Int32x8 {
	return Int32x8{x.lo.ConcatAddPairs(y.lo), x.hi.ConcatAddPairs(y.hi)}
}

// ConcatPermute128Scalars returns two halves. The indices 0 and 1 select the halves of x, and 2 and 3 the halves of y.
func (x Int32x8) ConcatPermute128Scalars(lo, hi uint8, y Int32x8) Int32x8 {
	halves := func(i uint8) archsimd.Int32x4 {
		switch i {
		case 0:
			return x.lo
		case 1:
			return x.hi
		case 2:
			return y.lo
		}
		return y.hi
	}
	return Int32x8{halves(lo), halves(hi)}
}

// ConcatPermuteScalarsGrouped is the method ConcatPermuteScalars for each half.
func (x Int32x8) ConcatPermuteScalarsGrouped(a, b, c, d uint8, y Int32x8) Int32x8 {
	order := uint16(a)<<12 | uint16(b)<<8 | uint16(c)<<4 | uint16(d)
	return Int32x8{shuffle(x.lo.ToBits(), y.lo.ToBits(), order).BitsToInt32(), shuffle(x.hi.ToBits(), y.hi.ToBits(), order).BitsToInt32()}
}

// ConvertToFloat32 is the method of the vectors for amd64.
func (x Int32x8) ConvertToFloat32() Float32x8 {
	return Float32x8{Int32x4{x.lo}.ConvertToFloat32().v, Int32x4{x.hi}.ConvertToFloat32().v}
}

// Equal is the method of the vectors for amd64.
func (x Int32x8) Equal(y Int32x8) Mask32x8 {
	return Mask32x8{x.lo.Equal(y.lo), x.hi.Equal(y.hi)}
}

// GetHi returns the upper half.
func (x Int32x8) GetHi() Int32x4 {
	return Int32x4{x.hi}
}

// GetLo returns the lower half.
func (x Int32x8) GetLo() Int32x4 {
	return Int32x4{x.lo}
}

// Greater is the method of the vectors for amd64.
func (x Int32x8) Greater(y Int32x8) Mask32x8 {
	return Mask32x8{x.lo.Greater(y.lo), x.hi.Greater(y.hi)}
}

// GreaterEqual is the method of the vectors for amd64.
func (x Int32x8) GreaterEqual(y Int32x8) Mask32x8 {
	return Mask32x8{x.lo.GreaterEqual(y.lo), x.hi.GreaterEqual(y.hi)}
}

// IfElse is the method of the vectors for amd64.
func (x Int32x8) IfElse(mask Mask32x8, y Int32x8) Int32x8 {
	return Int32x8{x.lo.IfElse(mask.lo, y.lo), x.hi.IfElse(mask.hi, y.hi)}
}

// InterleaveHiGrouped is the method of the vectors for amd64.
func (x Int32x8) InterleaveHiGrouped(y Int32x8) Int32x8 {
	return Int32x8{x.lo.InterleaveHi(y.lo), x.hi.InterleaveHi(y.hi)}
}

// InterleaveLoGrouped is the method of the vectors for amd64.
func (x Int32x8) InterleaveLoGrouped(y Int32x8) Int32x8 {
	return Int32x8{x.lo.InterleaveLo(y.lo), x.hi.InterleaveLo(y.hi)}
}

// Less is the method of the vectors for amd64.
func (x Int32x8) Less(y Int32x8) Mask32x8 {
	return Mask32x8{x.lo.Less(y.lo), x.hi.Less(y.hi)}
}

// Masked is the method of the vectors for amd64.
func (x Int32x8) Masked(mask Mask32x8) Int32x8 {
	return Int32x8{x.lo.Masked(mask.lo), x.hi.Masked(mask.hi)}
}

// Max returns the larger elements. If a floating-point value is not a number, the result is the element of y.
func (x Int32x8) Max(y Int32x8) Int32x8 {
	return Int32x8{x.lo.Max(y.lo), x.hi.Max(y.hi)}
}

// Min returns the smaller elements. If a floating-point value is not a number, the result is the element of y.
func (x Int32x8) Min(y Int32x8) Int32x8 {
	return Int32x8{x.lo.Min(y.lo), x.hi.Min(y.hi)}
}

// Mul is the method of the vectors for amd64.
func (x Int32x8) Mul(y Int32x8) Int32x8 {
	return Int32x8{x.lo.Mul(y.lo), x.hi.Mul(y.hi)}
}

// MulSign multiplies x by the sign of y, which is -1, 0 or 1.
func (x Int32x8) MulSign(y Int32x8) Int32x8 {
	return Int32x8{Int32x4{x.lo}.MulSign(Int32x4{y.lo}).v, Int32x4{x.hi}.MulSign(Int32x4{y.hi}).v}
}

// MulWidenEven multiplies the elements with an even index. The products have two times the bits.
func (x Int32x8) MulWidenEven(y Int32x8) Int64x4 {
	return Int64x4{Int32x4{x.lo}.MulWidenEven(Int32x4{y.lo}).v, Int32x4{x.hi}.MulWidenEven(Int32x4{y.hi}).v}
}

// Neg is the method of the vectors for amd64.
func (x Int32x8) Neg() Int32x8 {
	return Int32x8{x.lo.Neg(), x.hi.Neg()}
}

// Or is the method of the vectors for amd64.
func (x Int32x8) Or(y Int32x8) Int32x8 {
	return Int32x8{x.lo.Or(y.lo), x.hi.Or(y.hi)}
}

// Permute returns the elements at the indices. They can come from both halves.
func (x Int32x8) Permute(indices Uint32x8) Int32x8 {
	low, high := permute(x.lo.ToBits(), x.hi.ToBits(), indices)
	return Int32x8{low.BitsToInt32(), high.BitsToInt32()}
}

// PermuteScalarsGrouped is the method PermuteScalars for each half.
func (x Int32x8) PermuteScalarsGrouped(a, b, c, d uint8) Int32x8 {
	return x.ConcatPermuteScalarsGrouped(a, b, c, d, x)
}

// SaturateToInt16ConcatGrouped is the method of the vectors for amd64.
func (x Int32x8) SaturateToInt16ConcatGrouped(y Int32x8) Int16x16 {
	return Int16x16{Int32x4{x.lo}.SaturateToInt16Concat(Int32x4{y.lo}).v, Int32x4{x.hi}.SaturateToInt16Concat(Int32x4{y.hi}).v}
}

// SaturateToUint16ConcatGrouped is the method of the vectors for amd64.
func (x Int32x8) SaturateToUint16ConcatGrouped(y Int32x8) Uint16x16 {
	return Uint16x16{Int32x4{x.lo}.SaturateToUint16Concat(Int32x4{y.lo}).v, Int32x4{x.hi}.SaturateToUint16Concat(Int32x4{y.hi}).v}
}

// SetHi replaces the upper half.
func (x Int32x8) SetHi(y Int32x4) Int32x8 {
	return Int32x8{x.lo, y.v}
}

// SetLo replaces the lower half.
func (x Int32x8) SetLo(y Int32x4) Int32x8 {
	return Int32x8{y.v, x.hi}
}

// ShiftAllLeft is the method of the vectors for amd64.
func (x Int32x8) ShiftAllLeft(shift uint64) Int32x8 {
	return Int32x8{x.lo.ShiftAllLeft(shift), x.hi.ShiftAllLeft(shift)}
}

// ShiftAllRight is the method of the vectors for amd64.
func (x Int32x8) ShiftAllRight(shift uint64) Int32x8 {
	return Int32x8{x.lo.ShiftAllRight(shift), x.hi.ShiftAllRight(shift)}
}

// ShiftLeft shifts each element to the left by the number of bits in the same element of shift.
func (x Int32x8) ShiftLeft(shift Uint32x8) Int32x8 {
	return Int32x8{x.lo.Shift(shift.lo.BitsToInt32()), x.hi.Shift(shift.hi.BitsToInt32())}
}

// ShiftRight shifts each element to the right by the number of bits in the same element of shift.
func (x Int32x8) ShiftRight(shift Uint32x8) Int32x8 {
	return Int32x8{x.lo.Shift(shift.lo.BitsToInt32().Neg()), x.hi.Shift(shift.hi.BitsToInt32().Neg())}
}

// Store is the method of the vectors for amd64.
func (x Int32x8) Store(s []int32) {
	s = s[:8]
	x.lo.Store(s)
	x.hi.Store(s[4:])
}

// StoreArray is the method of the vectors for amd64.
func (x Int32x8) StoreArray(y *[8]int32) {
	x.lo.Store(y[:])
	x.hi.Store(y[4:])
}

// Sub is the method of the vectors for amd64.
func (x Int32x8) Sub(y Int32x8) Int32x8 {
	return Int32x8{x.lo.Sub(y.lo), x.hi.Sub(y.hi)}
}

// ToBits is the method of the vectors for amd64.
func (x Int32x8) ToBits() Uint32x8 {
	return Uint32x8{x.lo.ToBits(), x.hi.ToBits()}
}

// ToMask returns a mask with the elements that are not zero.
func (x Int32x8) ToMask() Mask32x8 {
	return Mask32x8{x.lo.ToMask(), x.hi.ToMask()}
}

// Xor is the method of the vectors for amd64.
func (x Int32x8) Xor(y Int32x8) Int32x8 {
	return Int32x8{x.lo.Xor(y.lo), x.hi.Xor(y.hi)}
}

// Add is the method of the vectors for amd64.
func (x Int64x4) Add(y Int64x4) Int64x4 {
	return Int64x4{x.lo.Add(y.lo), x.hi.Add(y.hi)}
}

// AsInt16x16 is the method of the vectors for amd64.
func (x Int64x4) AsInt16x16() Int16x16 {
	return Int16x16{x.lo.ToBits().ReshapeToUint16s().BitsToInt16(), x.hi.ToBits().ReshapeToUint16s().BitsToInt16()}
}

// AsInt32x8 is the method of the vectors for amd64.
func (x Int64x4) AsInt32x8() Int32x8 {
	return Int32x8{x.lo.ToBits().ReshapeToUint32s().BitsToInt32(), x.hi.ToBits().ReshapeToUint32s().BitsToInt32()}
}

// AsUint64x4 is the method of the vectors for amd64.
func (x Int64x4) AsUint64x4() Uint64x4 {
	return Uint64x4{x.lo.ToBits(), x.hi.ToBits()}
}

// GetHi returns the upper half.
func (x Int64x4) GetHi() Int64x2 {
	return Int64x2{x.hi}
}

// GetLo returns the lower half.
func (x Int64x4) GetLo() Int64x2 {
	return Int64x2{x.lo}
}

// Greater is the method of the vectors for amd64.
func (x Int64x4) Greater(y Int64x4) Mask64x4 {
	return Mask64x4{x.lo.Greater(y.lo), x.hi.Greater(y.hi)}
}

// IfElse is the method of the vectors for amd64.
func (x Int64x4) IfElse(mask Mask64x4, y Int64x4) Int64x4 {
	return Int64x4{x.lo.IfElse(mask.lo, y.lo), x.hi.IfElse(mask.hi, y.hi)}
}

// InterleaveHiGrouped is the method of the vectors for amd64.
func (x Int64x4) InterleaveHiGrouped(y Int64x4) Int64x4 {
	return Int64x4{x.lo.InterleaveHi(y.lo), x.hi.InterleaveHi(y.hi)}
}

// InterleaveLoGrouped is the method of the vectors for amd64.
func (x Int64x4) InterleaveLoGrouped(y Int64x4) Int64x4 {
	return Int64x4{x.lo.InterleaveLo(y.lo), x.hi.InterleaveLo(y.hi)}
}

// Store is the method of the vectors for amd64.
func (x Int64x4) Store(s []int64) {
	s = s[:4]
	x.lo.Store(s)
	x.hi.Store(s[2:])
}

// StoreArray is the method of the vectors for amd64.
func (x Int64x4) StoreArray(y *[4]int64) {
	x.lo.Store(y[:])
	x.hi.Store(y[2:])
}

// Sub is the method of the vectors for amd64.
func (x Int64x4) Sub(y Int64x4) Int64x4 {
	return Int64x4{x.lo.Sub(y.lo), x.hi.Sub(y.hi)}
}

// ToBits is the method of the vectors for amd64.
func (x Int64x4) ToBits() Uint64x4 {
	return Uint64x4{x.lo.ToBits(), x.hi.ToBits()}
}

// ToInt8x32 is the method of the vectors for amd64.
func (x Mask8x32) ToInt8x32() Int8x32 {
	return Int8x32{x.lo.ToInt8x16(), x.hi.ToInt8x16()}
}

// And is the method of the vectors for amd64.
func (x Mask16x16) And(y Mask16x16) Mask16x16 {
	return Mask16x16{x.lo.And(y.lo), x.hi.And(y.hi)}
}

// ToInt16x16 is the method of the vectors for amd64.
func (x Mask16x16) ToInt16x16() Int16x16 {
	return Int16x16{x.lo.ToInt16x8(), x.hi.ToInt16x8()}
}

// And is the method of the vectors for amd64.
func (x Mask32x8) And(y Mask32x8) Mask32x8 {
	return Mask32x8{x.lo.And(y.lo), x.hi.And(y.hi)}
}

// Or is the method of the vectors for amd64.
func (x Mask32x8) Or(y Mask32x8) Mask32x8 {
	return Mask32x8{x.lo.Or(y.lo), x.hi.Or(y.hi)}
}

// ToBits is the method of the vectors for amd64.
func (x Mask32x8) ToBits() uint8 {
	return Mask32x4{x.lo}.ToBits() | Mask32x4{x.hi}.ToBits()<<4
}

// ToInt32x8 is the method of the vectors for amd64.
func (x Mask32x8) ToInt32x8() Int32x8 {
	return Int32x8{x.lo.ToInt32x4(), x.hi.ToInt32x4()}
}

// Add is the method of the vectors for amd64.
func (x Uint8x32) Add(y Uint8x32) Uint8x32 {
	return Uint8x32{x.lo.Add(y.lo), x.hi.Add(y.hi)}
}

// AddSaturated is the method of the vectors for amd64.
func (x Uint8x32) AddSaturated(y Uint8x32) Uint8x32 {
	return Uint8x32{x.lo.AddSaturated(y.lo), x.hi.AddSaturated(y.hi)}
}

// And is the method of the vectors for amd64.
func (x Uint8x32) And(y Uint8x32) Uint8x32 {
	return Uint8x32{x.lo.And(y.lo), x.hi.And(y.hi)}
}

// AsInt16x16 is the method of the vectors for amd64.
func (x Uint8x32) AsInt16x16() Int16x16 {
	return Int16x16{x.lo.ReshapeToUint16s().BitsToInt16(), x.hi.ReshapeToUint16s().BitsToInt16()}
}

// AsInt32x8 is the method of the vectors for amd64.
func (x Uint8x32) AsInt32x8() Int32x8 {
	return Int32x8{x.lo.ReshapeToUint32s().BitsToInt32(), x.hi.ReshapeToUint32s().BitsToInt32()}
}

// AsInt8x32 is the method of the vectors for amd64.
func (x Uint8x32) AsInt8x32() Int8x32 {
	return Int8x32{x.lo.BitsToInt8(), x.hi.BitsToInt8()}
}

// AsUint16x16 is the method of the vectors for amd64.
func (x Uint8x32) AsUint16x16() Uint16x16 {
	return Uint16x16{x.lo.ReshapeToUint16s(), x.hi.ReshapeToUint16s()}
}

// AsUint32x8 is the method of the vectors for amd64.
func (x Uint8x32) AsUint32x8() Uint32x8 {
	return Uint32x8{x.lo.ReshapeToUint32s(), x.hi.ReshapeToUint32s()}
}

// AsUint64x4 is the method of the vectors for amd64.
func (x Uint8x32) AsUint64x4() Uint64x4 {
	return Uint64x4{x.lo.ReshapeToUint64s(), x.hi.ReshapeToUint64s()}
}

// Average is the method of the vectors for amd64.
func (x Uint8x32) Average(y Uint8x32) Uint8x32 {
	return Uint8x32{x.lo.Average(y.lo), x.hi.Average(y.hi)}
}

// BitsToInt8 is the method of the vectors for amd64.
func (x Uint8x32) BitsToInt8() Int8x32 {
	return Int8x32{x.lo.BitsToInt8(), x.hi.BitsToInt8()}
}

// ConcatShiftBytesRightGrouped is the method of the vectors for amd64.
func (x Uint8x32) ConcatShiftBytesRightGrouped(y Uint8x32, shift uint64) Uint8x32 {
	return Uint8x32{x.lo.ConcatShiftBytesRight(y.lo, shift), x.hi.ConcatShiftBytesRight(y.hi, shift)}
}

// DotProductPairsSaturated multiplies the elements, adds the products of adjacent elements and limits the sums.
func (x Uint8x32) DotProductPairsSaturated(y Int8x32) Int16x16 {
	return Int16x16{Uint8x16{x.lo}.DotProductPairsSaturated(Int8x16{y.lo}).v, Uint8x16{x.hi}.DotProductPairsSaturated(Int8x16{y.hi}).v}
}

// Equal is the method of the vectors for amd64.
func (x Uint8x32) Equal(y Uint8x32) Mask8x32 {
	return Mask8x32{x.lo.Equal(y.lo), x.hi.Equal(y.hi)}
}

// GetHi returns the upper half.
func (x Uint8x32) GetHi() Uint8x16 {
	return Uint8x16{x.hi}
}

// GetLo returns the lower half.
func (x Uint8x32) GetLo() Uint8x16 {
	return Uint8x16{x.lo}
}

// IfElse is the method of the vectors for amd64.
func (x Uint8x32) IfElse(mask Mask8x32, y Uint8x32) Uint8x32 {
	return Uint8x32{x.lo.IfElse(mask.lo, y.lo), x.hi.IfElse(mask.hi, y.hi)}
}

// Max returns the larger elements. If a floating-point value is not a number, the result is the element of y.
func (x Uint8x32) Max(y Uint8x32) Uint8x32 {
	return Uint8x32{x.lo.Max(y.lo), x.hi.Max(y.hi)}
}

// Min returns the smaller elements. If a floating-point value is not a number, the result is the element of y.
func (x Uint8x32) Min(y Uint8x32) Uint8x32 {
	return Uint8x32{x.lo.Min(y.lo), x.hi.Min(y.hi)}
}

// Not is the method of the vectors for amd64.
func (x Uint8x32) Not() Uint8x32 {
	return Uint8x32{x.lo.Not(), x.hi.Not()}
}

// Or is the method of the vectors for amd64.
func (x Uint8x32) Or(y Uint8x32) Uint8x32 {
	return Uint8x32{x.lo.Or(y.lo), x.hi.Or(y.hi)}
}

// PermuteOrZeroGrouped is the method PermuteOrZero for each half.
func (x Uint8x32) PermuteOrZeroGrouped(indices Int8x32) Uint8x32 {
	used := archsimd.BroadcastUint8x16(0x8F)
	return Uint8x32{x.lo.LookupOrZero(indices.lo.ToBits().And(used)), x.hi.LookupOrZero(indices.hi.ToBits().And(used))}
}

// ReshapeToUint16s is the method of the vectors for amd64.
func (x Uint8x32) ReshapeToUint16s() Uint16x16 {
	return Uint16x16{x.lo.ReshapeToUint16s(), x.hi.ReshapeToUint16s()}
}

// ReshapeToUint32s is the method of the vectors for amd64.
func (x Uint8x32) ReshapeToUint32s() Uint32x8 {
	return Uint32x8{x.lo.ReshapeToUint32s(), x.hi.ReshapeToUint32s()}
}

// ReshapeToUint64s is the method of the vectors for amd64.
func (x Uint8x32) ReshapeToUint64s() Uint64x4 {
	return Uint64x4{x.lo.ReshapeToUint64s(), x.hi.ReshapeToUint64s()}
}

// SetHi replaces the upper half.
func (x Uint8x32) SetHi(y Uint8x16) Uint8x32 {
	return Uint8x32{x.lo, y.v}
}

// SetLo replaces the lower half.
func (x Uint8x32) SetLo(y Uint8x16) Uint8x32 {
	return Uint8x32{y.v, x.hi}
}

// Store is the method of the vectors for amd64.
func (x Uint8x32) Store(s []uint8) {
	s = s[:32]
	x.lo.Store(s)
	x.hi.Store(s[16:])
}

// StoreArray is the method of the vectors for amd64.
func (x Uint8x32) StoreArray(y *[32]uint8) {
	x.lo.Store(y[:])
	x.hi.Store(y[16:])
}

// Sub is the method of the vectors for amd64.
func (x Uint8x32) Sub(y Uint8x32) Uint8x32 {
	return Uint8x32{x.lo.Sub(y.lo), x.hi.Sub(y.hi)}
}

// SubSaturated is the method of the vectors for amd64.
func (x Uint8x32) SubSaturated(y Uint8x32) Uint8x32 {
	return Uint8x32{x.lo.SubSaturated(y.lo), x.hi.SubSaturated(y.hi)}
}

// SumOf8AbsDiff adds the absolute differences of each group of 8 bytes.
func (x Uint8x32) SumOf8AbsDiff(y Uint8x32) Uint64x4 {
	return Uint64x4{Uint8x16{x.lo}.SumOf8AbsDiff(Uint8x16{y.lo}).v, Uint8x16{x.hi}.SumOf8AbsDiff(Uint8x16{y.hi}).v}
}

// Xor is the method of the vectors for amd64.
func (x Uint8x32) Xor(y Uint8x32) Uint8x32 {
	return Uint8x32{x.lo.Xor(y.lo), x.hi.Xor(y.hi)}
}

// Add is the method of the vectors for amd64.
func (x Uint16x16) Add(y Uint16x16) Uint16x16 {
	return Uint16x16{x.lo.Add(y.lo), x.hi.Add(y.hi)}
}

// AddSaturated is the method of the vectors for amd64.
func (x Uint16x16) AddSaturated(y Uint16x16) Uint16x16 {
	return Uint16x16{x.lo.AddSaturated(y.lo), x.hi.AddSaturated(y.hi)}
}

// And is the method of the vectors for amd64.
func (x Uint16x16) And(y Uint16x16) Uint16x16 {
	return Uint16x16{x.lo.And(y.lo), x.hi.And(y.hi)}
}

// AndNot is the method of the vectors for amd64.
func (x Uint16x16) AndNot(y Uint16x16) Uint16x16 {
	return Uint16x16{x.lo.AndNot(y.lo), x.hi.AndNot(y.hi)}
}

// AsInt16x16 is the method of the vectors for amd64.
func (x Uint16x16) AsInt16x16() Int16x16 {
	return Int16x16{x.lo.BitsToInt16(), x.hi.BitsToInt16()}
}

// AsInt8x32 is the method of the vectors for amd64.
func (x Uint16x16) AsInt8x32() Int8x32 {
	return Int8x32{x.lo.ReshapeToUint8s().BitsToInt8(), x.hi.ReshapeToUint8s().BitsToInt8()}
}

// AsUint8x32 is the method of the vectors for amd64.
func (x Uint16x16) AsUint8x32() Uint8x32 {
	return Uint8x32{x.lo.ReshapeToUint8s(), x.hi.ReshapeToUint8s()}
}

// Average is the method of the vectors for amd64.
func (x Uint16x16) Average(y Uint16x16) Uint16x16 {
	return Uint16x16{x.lo.Average(y.lo), x.hi.Average(y.hi)}
}

// BitsToInt16 is the method of the vectors for amd64.
func (x Uint16x16) BitsToInt16() Int16x16 {
	return Int16x16{x.lo.BitsToInt16(), x.hi.BitsToInt16()}
}

// GetHi returns the upper half.
func (x Uint16x16) GetHi() Uint16x8 {
	return Uint16x8{x.hi}
}

// GetLo returns the lower half.
func (x Uint16x16) GetLo() Uint16x8 {
	return Uint16x8{x.lo}
}

// Masked is the method of the vectors for amd64.
func (x Uint16x16) Masked(mask Mask16x16) Uint16x16 {
	return Uint16x16{x.lo.Masked(mask.lo), x.hi.Masked(mask.hi)}
}

// Max returns the larger elements. If a floating-point value is not a number, the result is the element of y.
func (x Uint16x16) Max(y Uint16x16) Uint16x16 {
	return Uint16x16{x.lo.Max(y.lo), x.hi.Max(y.hi)}
}

// Min returns the smaller elements. If a floating-point value is not a number, the result is the element of y.
func (x Uint16x16) Min(y Uint16x16) Uint16x16 {
	return Uint16x16{x.lo.Min(y.lo), x.hi.Min(y.hi)}
}

// Mul is the method of the vectors for amd64.
func (x Uint16x16) Mul(y Uint16x16) Uint16x16 {
	return Uint16x16{x.lo.Mul(y.lo), x.hi.Mul(y.hi)}
}

// MulHigh returns the upper 16 bits of the products.
func (x Uint16x16) MulHigh(y Uint16x16) Uint16x16 {
	return Uint16x16{Uint16x8{x.lo}.MulHigh(Uint16x8{y.lo}).v, Uint16x8{x.hi}.MulHigh(Uint16x8{y.hi}).v}
}

// NotEqual is the method of the vectors for amd64.
func (x Uint16x16) NotEqual(y Uint16x16) Mask16x16 {
	return Mask16x16{x.lo.NotEqual(y.lo), x.hi.NotEqual(y.hi)}
}

// Or is the method of the vectors for amd64.
func (x Uint16x16) Or(y Uint16x16) Uint16x16 {
	return Uint16x16{x.lo.Or(y.lo), x.hi.Or(y.hi)}
}

// ReshapeToUint32s is the method of the vectors for amd64.
func (x Uint16x16) ReshapeToUint32s() Uint32x8 {
	return Uint32x8{x.lo.ReshapeToUint32s(), x.hi.ReshapeToUint32s()}
}

// ReshapeToUint64s is the method of the vectors for amd64.
func (x Uint16x16) ReshapeToUint64s() Uint64x4 {
	return Uint64x4{x.lo.ReshapeToUint64s(), x.hi.ReshapeToUint64s()}
}

// ReshapeToUint8s is the method of the vectors for amd64.
func (x Uint16x16) ReshapeToUint8s() Uint8x32 {
	return Uint8x32{x.lo.ReshapeToUint8s(), x.hi.ReshapeToUint8s()}
}

// SetHi replaces the upper half.
func (x Uint16x16) SetHi(y Uint16x8) Uint16x16 {
	return Uint16x16{x.lo, y.v}
}

// SetLo replaces the lower half.
func (x Uint16x16) SetLo(y Uint16x8) Uint16x16 {
	return Uint16x16{y.v, x.hi}
}

// ShiftAllLeft is the method of the vectors for amd64.
func (x Uint16x16) ShiftAllLeft(shift uint64) Uint16x16 {
	return Uint16x16{x.lo.ShiftAllLeft(shift), x.hi.ShiftAllLeft(shift)}
}

// ShiftAllRight is the method of the vectors for amd64.
func (x Uint16x16) ShiftAllRight(shift uint64) Uint16x16 {
	return Uint16x16{x.lo.ShiftAllRight(shift), x.hi.ShiftAllRight(shift)}
}

// Store is the method of the vectors for amd64.
func (x Uint16x16) Store(s []uint16) {
	s = s[:16]
	x.lo.Store(s)
	x.hi.Store(s[8:])
}

// StoreArray is the method of the vectors for amd64.
func (x Uint16x16) StoreArray(y *[16]uint16) {
	x.lo.Store(y[:])
	x.hi.Store(y[8:])
}

// Sub is the method of the vectors for amd64.
func (x Uint16x16) Sub(y Uint16x16) Uint16x16 {
	return Uint16x16{x.lo.Sub(y.lo), x.hi.Sub(y.hi)}
}

// SubSaturated is the method of the vectors for amd64.
func (x Uint16x16) SubSaturated(y Uint16x16) Uint16x16 {
	return Uint16x16{x.lo.SubSaturated(y.lo), x.hi.SubSaturated(y.hi)}
}

// Add is the method of the vectors for amd64.
func (x Uint32x8) Add(y Uint32x8) Uint32x8 {
	return Uint32x8{x.lo.Add(y.lo), x.hi.Add(y.hi)}
}

// And is the method of the vectors for amd64.
func (x Uint32x8) And(y Uint32x8) Uint32x8 {
	return Uint32x8{x.lo.And(y.lo), x.hi.And(y.hi)}
}

// AsInt16x16 is the method of the vectors for amd64.
func (x Uint32x8) AsInt16x16() Int16x16 {
	return Int16x16{x.lo.ReshapeToUint16s().BitsToInt16(), x.hi.ReshapeToUint16s().BitsToInt16()}
}

// AsInt32x8 is the method of the vectors for amd64.
func (x Uint32x8) AsInt32x8() Int32x8 {
	return Int32x8{x.lo.BitsToInt32(), x.hi.BitsToInt32()}
}

// AsUint64x4 is the method of the vectors for amd64.
func (x Uint32x8) AsUint64x4() Uint64x4 {
	return Uint64x4{x.lo.ReshapeToUint64s(), x.hi.ReshapeToUint64s()}
}

// AsUint8x32 is the method of the vectors for amd64.
func (x Uint32x8) AsUint8x32() Uint8x32 {
	return Uint8x32{x.lo.ReshapeToUint8s(), x.hi.ReshapeToUint8s()}
}

// BitsToFloat32 is the method of the vectors for amd64.
func (x Uint32x8) BitsToFloat32() Float32x8 {
	return Float32x8{x.lo.BitsToFloat32(), x.hi.BitsToFloat32()}
}

// BitsToInt32 is the method of the vectors for amd64.
func (x Uint32x8) BitsToInt32() Int32x8 {
	return Int32x8{x.lo.BitsToInt32(), x.hi.BitsToInt32()}
}

// GetHi returns the upper half.
func (x Uint32x8) GetHi() Uint32x4 {
	return Uint32x4{x.hi}
}

// GetLo returns the lower half.
func (x Uint32x8) GetLo() Uint32x4 {
	return Uint32x4{x.lo}
}

// Min returns the smaller elements. If a floating-point value is not a number, the result is the element of y.
func (x Uint32x8) Min(y Uint32x8) Uint32x8 {
	return Uint32x8{x.lo.Min(y.lo), x.hi.Min(y.hi)}
}

// Mul is the method of the vectors for amd64.
func (x Uint32x8) Mul(y Uint32x8) Uint32x8 {
	return Uint32x8{x.lo.Mul(y.lo), x.hi.Mul(y.hi)}
}

// MulWidenEven multiplies the elements with an even index. The products have two times the bits.
func (x Uint32x8) MulWidenEven(y Uint32x8) Uint64x4 {
	return Uint64x4{Uint32x4{x.lo}.MulWidenEven(Uint32x4{y.lo}).v, Uint32x4{x.hi}.MulWidenEven(Uint32x4{y.hi}).v}
}

// Or is the method of the vectors for amd64.
func (x Uint32x8) Or(y Uint32x8) Uint32x8 {
	return Uint32x8{x.lo.Or(y.lo), x.hi.Or(y.hi)}
}

// Permute returns the elements at the indices. They can come from both halves.
func (x Uint32x8) Permute(indices Uint32x8) Uint32x8 {
	low, high := permute(x.lo, x.hi, indices)
	return Uint32x8{low, high}
}

// ReshapeToUint16s is the method of the vectors for amd64.
func (x Uint32x8) ReshapeToUint16s() Uint16x16 {
	return Uint16x16{x.lo.ReshapeToUint16s(), x.hi.ReshapeToUint16s()}
}

// ReshapeToUint64s is the method of the vectors for amd64.
func (x Uint32x8) ReshapeToUint64s() Uint64x4 {
	return Uint64x4{x.lo.ReshapeToUint64s(), x.hi.ReshapeToUint64s()}
}

// ReshapeToUint8s is the method of the vectors for amd64.
func (x Uint32x8) ReshapeToUint8s() Uint8x32 {
	return Uint8x32{x.lo.ReshapeToUint8s(), x.hi.ReshapeToUint8s()}
}

// ShiftAllLeft is the method of the vectors for amd64.
func (x Uint32x8) ShiftAllLeft(shift uint64) Uint32x8 {
	return Uint32x8{x.lo.ShiftAllLeft(shift), x.hi.ShiftAllLeft(shift)}
}

// ShiftAllRight is the method of the vectors for amd64.
func (x Uint32x8) ShiftAllRight(shift uint64) Uint32x8 {
	return Uint32x8{x.lo.ShiftAllRight(shift), x.hi.ShiftAllRight(shift)}
}

// ShiftRight shifts each element to the right by the number of bits in the same element of shift.
func (x Uint32x8) ShiftRight(shift Uint32x8) Uint32x8 {
	return Uint32x8{x.lo.Shift(shift.lo.BitsToInt32().Neg()), x.hi.Shift(shift.hi.BitsToInt32().Neg())}
}

// Store is the method of the vectors for amd64.
func (x Uint32x8) Store(s []uint32) {
	s = s[:8]
	x.lo.Store(s)
	x.hi.Store(s[4:])
}

// StoreArray is the method of the vectors for amd64.
func (x Uint32x8) StoreArray(y *[8]uint32) {
	x.lo.Store(y[:])
	x.hi.Store(y[4:])
}

// Sub is the method of the vectors for amd64.
func (x Uint32x8) Sub(y Uint32x8) Uint32x8 {
	return Uint32x8{x.lo.Sub(y.lo), x.hi.Sub(y.hi)}
}

// Xor is the method of the vectors for amd64.
func (x Uint32x8) Xor(y Uint32x8) Uint32x8 {
	return Uint32x8{x.lo.Xor(y.lo), x.hi.Xor(y.hi)}
}

// Add is the method of the vectors for amd64.
func (x Uint64x4) Add(y Uint64x4) Uint64x4 {
	return Uint64x4{x.lo.Add(y.lo), x.hi.Add(y.hi)}
}

// And is the method of the vectors for amd64.
func (x Uint64x4) And(y Uint64x4) Uint64x4 {
	return Uint64x4{x.lo.And(y.lo), x.hi.And(y.hi)}
}

// AsInt16x16 is the method of the vectors for amd64.
func (x Uint64x4) AsInt16x16() Int16x16 {
	return Int16x16{x.lo.ReshapeToUint16s().BitsToInt16(), x.hi.ReshapeToUint16s().BitsToInt16()}
}

// AsInt32x8 is the method of the vectors for amd64.
func (x Uint64x4) AsInt32x8() Int32x8 {
	return Int32x8{x.lo.ReshapeToUint32s().BitsToInt32(), x.hi.ReshapeToUint32s().BitsToInt32()}
}

// AsInt64x4 is the method of the vectors for amd64.
func (x Uint64x4) AsInt64x4() Int64x4 {
	return Int64x4{x.lo.BitsToInt64(), x.hi.BitsToInt64()}
}

// AsUint32x8 is the method of the vectors for amd64.
func (x Uint64x4) AsUint32x8() Uint32x8 {
	return Uint32x8{x.lo.ReshapeToUint32s(), x.hi.ReshapeToUint32s()}
}

// AsUint8x32 is the method of the vectors for amd64.
func (x Uint64x4) AsUint8x32() Uint8x32 {
	return Uint8x32{x.lo.ReshapeToUint8s(), x.hi.ReshapeToUint8s()}
}

// BitsToInt64 is the method of the vectors for amd64.
func (x Uint64x4) BitsToInt64() Int64x4 {
	return Int64x4{x.lo.BitsToInt64(), x.hi.BitsToInt64()}
}

// GetHi returns the upper half.
func (x Uint64x4) GetHi() Uint64x2 {
	return Uint64x2{x.hi}
}

// GetLo returns the lower half.
func (x Uint64x4) GetLo() Uint64x2 {
	return Uint64x2{x.lo}
}

// Masked is the method of the vectors for amd64.
func (x Uint64x4) Masked(mask Mask64x4) Uint64x4 {
	return Uint64x4{x.lo.Masked(mask.lo), x.hi.Masked(mask.hi)}
}

// Or is the method of the vectors for amd64.
func (x Uint64x4) Or(y Uint64x4) Uint64x4 {
	return Uint64x4{x.lo.Or(y.lo), x.hi.Or(y.hi)}
}

// ReshapeToUint16s is the method of the vectors for amd64.
func (x Uint64x4) ReshapeToUint16s() Uint16x16 {
	return Uint16x16{x.lo.ReshapeToUint16s(), x.hi.ReshapeToUint16s()}
}

// ReshapeToUint32s is the method of the vectors for amd64.
func (x Uint64x4) ReshapeToUint32s() Uint32x8 {
	return Uint32x8{x.lo.ReshapeToUint32s(), x.hi.ReshapeToUint32s()}
}

// ReshapeToUint8s is the method of the vectors for amd64.
func (x Uint64x4) ReshapeToUint8s() Uint8x32 {
	return Uint8x32{x.lo.ReshapeToUint8s(), x.hi.ReshapeToUint8s()}
}

// SetHi replaces the upper half.
func (x Uint64x4) SetHi(y Uint64x2) Uint64x4 {
	return Uint64x4{x.lo, y.v}
}

// SetLo replaces the lower half.
func (x Uint64x4) SetLo(y Uint64x2) Uint64x4 {
	return Uint64x4{y.v, x.hi}
}

// ShiftAllLeft is the method of the vectors for amd64.
func (x Uint64x4) ShiftAllLeft(shift uint64) Uint64x4 {
	return Uint64x4{x.lo.ShiftAllLeft(shift), x.hi.ShiftAllLeft(shift)}
}

// ShiftAllRight is the method of the vectors for amd64.
func (x Uint64x4) ShiftAllRight(shift uint64) Uint64x4 {
	return Uint64x4{x.lo.ShiftAllRight(shift), x.hi.ShiftAllRight(shift)}
}

// ShiftRight shifts each element to the right by the number of bits in the same element of shift.
func (x Uint64x4) ShiftRight(shift Uint64x4) Uint64x4 {
	return Uint64x4{x.lo.Shift(shift.lo.BitsToInt64().Neg()), x.hi.Shift(shift.hi.BitsToInt64().Neg())}
}

// Store is the method of the vectors for amd64.
func (x Uint64x4) Store(s []uint64) {
	s = s[:4]
	x.lo.Store(s)
	x.hi.Store(s[2:])
}

// StoreArray is the method of the vectors for amd64.
func (x Uint64x4) StoreArray(y *[4]uint64) {
	x.lo.Store(y[:])
	x.hi.Store(y[2:])
}

// Sub is the method of the vectors for amd64.
func (x Uint64x4) Sub(y Uint64x4) Uint64x4 {
	return Uint64x4{x.lo.Sub(y.lo), x.hi.Sub(y.hi)}
}
