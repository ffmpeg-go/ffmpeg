// Vector code for the filters that transpose or blur a picture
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

package picture

import (
	"math"
	"math/bits"
	"simd/archsimd"

	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	supported := archsimd.X86.AVX2()
	transposeBytes.Add("avx2", transposeBytesAVX2, supported)
	transposeWords.Add("avx2", transposeWordsAVX2, supported)
	transposeLongs.Add("avx2", transposeLongsAVX2, supported)
	roundFloats.Add("avx2", roundFloatsAVX2, supported)
	averageBytes.move.Add("avx2", moveByteSumsAVX2, supported)
	averageWords.move.Add("avx2", moveWordSumsAVX2, supported)
	averageBytes.mean.Add("avx2", meanOfByteSpansAVX2, supported)
	averageWords.mean.Add("avx2", meanOfWordSpansAVX2, supported)
}

// longs is a vector of four values with 32 bits.
type longs = archsimd.Uint32x4

// transposeFour exchanges the rows and the columns of a square with four rows.
//
// Parameters:
//   - a, b, c, d: the rows.
func transposeFour(a, b, c, d longs) (longs, longs, longs, longs) {
	low, nextLow := a.InterleaveLo(b).ReshapeToUint64s(), c.InterleaveLo(d).ReshapeToUint64s()
	high, nextHigh := a.InterleaveHi(b).ReshapeToUint64s(), c.InterleaveHi(d).ReshapeToUint64s()
	return low.InterleaveLo(nextLow).ReshapeToUint32s(), low.InterleaveHi(nextLow).ReshapeToUint32s(),
		high.InterleaveLo(nextHigh).ReshapeToUint32s(), high.InterleaveHi(nextHigh).ReshapeToUint32s()
}

// byteSquareOrder transposes a square with four rows of four bytes.
var byteSquareOrder = [16]int8{0, 4, 8, 12, 1, 5, 9, 13, 2, 6, 10, 14, 3, 7, 11, 15}

// transposeBytesAVX2 is [transposeSquare] for bytes. It transposes groups of four bytes, and then the bytes in the groups.
//
// Parameters: refer to squareFunc.
func transposeBytesAVX2(dst, src [][]uint8, left, top, width, height int) {
	if width != transposeBlock || height != transposeBlock {
		transposeSquare(dst, src, left, top, width, height)
		return
	}
	pixels.PrepareSmallVectors()
	var parts [4][4]longs // The first index is the group of rows in dst, and the second one is the group of columns.
	order := archsimd.LoadInt8x16Array(&byteSquareOrder)
	for i := range 4 {
		rows := src[left+4*i:][:4]
		load := func(row []uint8) longs { return archsimd.LoadUint8x16(row[top:]).ReshapeToUint32s() }
		a, b, c, d := transposeFour(load(rows[0]), load(rows[1]), load(rows[2]), load(rows[3]))
		parts[0][i] = a.ReshapeToUint8s().PermuteOrZero(order).ReshapeToUint32s()
		parts[1][i] = b.ReshapeToUint8s().PermuteOrZero(order).ReshapeToUint32s()
		parts[2][i] = c.ReshapeToUint8s().PermuteOrZero(order).ReshapeToUint32s()
		parts[3][i] = d.ReshapeToUint8s().PermuteOrZero(order).ReshapeToUint32s()
	}
	for i := range parts {
		rows, p := dst[top+4*i:][:4], &parts[i]
		a, b, c, d := transposeFour(p[0], p[1], p[2], p[3])
		a.ReshapeToUint8s().Store(rows[0][left:])
		b.ReshapeToUint8s().Store(rows[1][left:])
		c.ReshapeToUint8s().Store(rows[2][left:])
		d.ReshapeToUint8s().Store(rows[3][left:])
	}
}

// transposeWordsAVX2 is [transposeSquare] for values with 16 bits. It operates on squares with eight rows.
//
// Parameters: refer to squareFunc.
func transposeWordsAVX2(dst, src [][]uint16, left, top, width, height int) {
	if width != transposeBlock || height != transposeBlock {
		transposeSquare(dst, src, left, top, width, height)
		return
	}
	pixels.PrepareSmallVectors()
	for i := range 4 {
		x, y := left+i&1*8, top+i>>1*8
		from, to := src[x:][:8], dst[y:][:8]
		low := func(j int) longs {
			return archsimd.LoadUint16x8(from[j][y:]).InterleaveLo(archsimd.LoadUint16x8(from[j+1][y:])).ReshapeToUint32s()
		}
		high := func(j int) longs {
			return archsimd.LoadUint16x8(from[j][y:]).InterleaveHi(archsimd.LoadUint16x8(from[j+1][y:])).ReshapeToUint32s()
		}
		// Each vector has two rows with four values of the result.
		half := func(to [][]uint16, a, b, c, d longs) {
			ab, cd := a.InterleaveLo(b).ReshapeToUint64s(), c.InterleaveLo(d).ReshapeToUint64s()
			ab.InterleaveLo(cd).ReshapeToUint16s().Store(to[0][x:])
			ab.InterleaveHi(cd).ReshapeToUint16s().Store(to[1][x:])
			ab, cd = a.InterleaveHi(b).ReshapeToUint64s(), c.InterleaveHi(d).ReshapeToUint64s()
			ab.InterleaveLo(cd).ReshapeToUint16s().Store(to[2][x:])
			ab.InterleaveHi(cd).ReshapeToUint16s().Store(to[3][x:])
		}
		half(to[:4], low(0), low(2), low(4), low(6))
		half(to[4:], high(0), high(2), high(4), high(6))
	}
}

// transposeLongsAVX2 is [transposeSquare] for values with 32 bits. It operates on squares with four rows.
//
// Parameters: refer to squareFunc.
func transposeLongsAVX2(dst, src [][]uint32, left, top, width, height int) {
	if width != transposeBlock || height != transposeBlock {
		transposeSquare(dst, src, left, top, width, height)
		return
	}
	pixels.PrepareSmallVectors()
	for x := left; x < left+transposeBlock; x += 4 {
		from := src[x:][:4]
		for y := top; y < top+transposeBlock; y += 4 {
			a, b, c, d := transposeFour(archsimd.LoadUint32x4(from[0][y:]), archsimd.LoadUint32x4(from[1][y:]),
				archsimd.LoadUint32x4(from[2][y:]), archsimd.LoadUint32x4(from[3][y:]))
			to := dst[y:][:4]
			a.Store(to[0][x:])
			b.Store(to[1][x:])
			c.Store(to[2][x:])
			d.Store(to[3][x:])
		}
	}
}

// roundFloatsAVX2 is [roundFloatsPlain] with vectors.
//
// Parameters: refer to roundFloatsPlain.
func roundFloatsAVX2(values []float32, factor, limit float32) {
	factors, high := archsimd.BroadcastFloat32x8(factor), archsimd.BroadcastFloat32x8(limit)
	for len(values) >= 8 {
		archsimd.LoadFloat32x8(values).Mul(factors).Max(archsimd.Float32x8{}).Min(high).Round().Store(values)
		values = values[8:]
	}
	archsimd.ClearAVXUpperBits()
	roundFloatsPlain(values, factor, limit)
}

// moveByteSumsAVX2 is [moveSums] for bytes.
//
// Parameters: refer to moveSums.
func moveByteSumsAVX2(sums []uint32, added, removed []uint8) {
	done := 0
	for ; done+16 <= len(sums); done += 16 {
		change := archsimd.LoadUint8x16(added[done:]).ExtendToUint16().Sub(archsimd.LoadUint8x16(removed[done:]).ExtendToUint16())
		low, high := change.GetLo().BitsToInt16().ExtendToInt32().ToBits(), change.GetHi().BitsToInt16().ExtendToInt32().ToBits()
		archsimd.LoadUint32x8(sums[done:]).Add(low).Store(sums[done:])
		archsimd.LoadUint32x8(sums[done+8:]).Add(high).Store(sums[done+8:])
	}
	archsimd.ClearAVXUpperBits()
	moveSums(sums[done:], added[done:], removed[done:])
}

// moveWordSumsAVX2 is [moveSums] for values with 16 bits.
//
// Parameters: refer to moveSums.
func moveWordSumsAVX2(sums []uint32, added, removed []uint16) {
	done := 0
	for ; done+8 <= len(sums); done += 8 {
		a, b := archsimd.LoadUint16x8(added[done:]).ExtendToUint32(), archsimd.LoadUint16x8(removed[done:]).ExtendToUint32()
		archsimd.LoadUint32x8(sums[done:]).Add(a).Sub(b).Store(sums[done:])
	}
	archsimd.ClearAVXUpperBits()
	moveSums(sums[done:], added[done:], removed[done:])
}

// division divides numbers that are less than 1<<31 by a constant number.
type division struct {
	reciprocal archsimd.Uint32x8
	shift      archsimd.Uint64x4
	bytes      archsimd.Int8x32  // The order of the bytes in each half of a vector with 16 results.
	groups     archsimd.Uint32x8 // The order of the groups of two results.
}

// divisionBytes and divisionGroups have the values for bytes and groups in [division].
var (
	divisionBytes = [32]int8{0, 1, 8, 9, 2, 3, 10, 11, 4, 5, 12, 13, 6, 7, 14, 15,
		0, 1, 8, 9, 2, 3, 10, 11, 4, 5, 12, 13, 6, 7, 14, 15}
	divisionGroups = [8]uint32{0, 4, 1, 5, 2, 6, 3, 7}
)

// newDivision calculates the constants.
//
// Parameters:
//   - count: the divisor. It must be odd and more than 1.
func newDivision(count int) division {
	// The reciprocal has 32 bits, and its error is less than one unit. Thus the results are exact.
	extra := bits.Len(uint(count)) - 1
	return division{archsimd.BroadcastUint32x8(uint32(uint64(1)<<(32+extra)/uint64(count) + 1)), archsimd.BroadcastUint64x4(uint64(32 + extra)),
		archsimd.LoadInt8x32Array(&divisionBytes), archsimd.LoadUint32x8Array(&divisionGroups)}
}

// means returns 16 results of [meanOfSpans].
//
// Parameters:
//   - first, last: the totals.
func (d *division) means(first, last []uint64) archsimd.Uint16x16 {
	four := func(first, last []uint64) archsimd.Uint64x4 {
		sum := archsimd.LoadUint64x4(last).Sub(archsimd.LoadUint64x4(first))
		return sum.ReshapeToUint32s().MulWidenEven(d.reciprocal).ShiftRight(d.shift)
	}
	first, last = first[:16], last[:16]
	v := four(first, last).Or(four(first[4:], last[4:]).ShiftAllLeft(16)).
		Or(four(first[8:], last[8:]).ShiftAllLeft(32)).Or(four(first[12:], last[12:]).ShiftAllLeft(48))
	return v.ReshapeToUint8s().PermuteOrZeroGrouped(d.bytes).ReshapeToUint32s().Permute(d.groups).ReshapeToUint16s()
}

// meanOfByteSpansAVX2 is [meanOfSpans] for bytes.
//
// Parameters: refer to meanOfSpans.
func meanOfByteSpansAVX2(dst []uint8, first, last []uint64, count int) {
	done := 0
	if count > 1 && count <= math.MaxInt32/math.MaxUint8 {
		d := newDivision(count)
		for ; done+16 <= len(dst); done += 16 {
			v := d.means(first[done:], last[done:])
			lowBytes(v.GetLo(), v.GetHi()).Store(dst[done:])
		}
	}
	archsimd.ClearAVXUpperBits()
	meanOfSpans(dst[done:], first[done:], last[done:], count)
}

// meanOfWordSpansAVX2 is [meanOfSpans] for values with 16 bits.
//
// Parameters: refer to meanOfSpans.
func meanOfWordSpansAVX2(dst []uint16, first, last []uint64, count int) {
	done := 0
	if count > 1 && count <= math.MaxInt32/math.MaxUint16 {
		d := newDivision(count)
		for ; done+16 <= len(dst); done += 16 {
			d.means(first[done:], last[done:]).Store(dst[done:])
		}
	}
	archsimd.ClearAVXUpperBits()
	meanOfSpans(dst[done:], first[done:], last[done:], count)
}
