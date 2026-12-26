// Vector code for the HEVC decoder
// Copyright (C) 2012 - 2013 Guillaume Martres
// Copyright (C) 2012 - 2013 Mickael Raulet
// Copyright (C) 2012 - 2013 Gildas Cocherel
// Copyright (C) 2012 - 2013 Wassim Hamidouche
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

// Ported to Go from libavcodec/hevc/dsp_template.c in FFmpeg 9.1.

//go:build goexperiment.simd && (amd64 || arm64)

package hevc

import (
	"encoding/binary"
	"math"
	_ "simd/archsimd" // The compiler can then inline the methods of the vectors.
	"unsafe"

	"github.com/avsuite-go/ffmpeg/internal/pixels"
	"github.com/avsuite-go/ffmpeg/internal/vec"
)

func init() {
	hasAVX2 := vec.HasAVX2()
	byteKernels.Add(vec.NameAVX2, byteVectors, hasAVX2)
	wordKernels.Add(vec.NameAVX2, wordVectors, hasAVX2)
	transformKernels.Add(vec.NameAVX2, invertTransformAVX2, hasAVX2)
	addAssembly() // This is last, because the assembly code is the fastest.
}

// byteVectors has the vector functions for samples of 8 bits.
var byteVectors = func() kernels[uint8] {
	bytes := plainKernels[uint8]()
	bytes.addResidual, bytes.interpolate = addResidualBytesAVX2, interpolateBytesAVX2
	bytes.round, bytes.average = roundBytesAVX2, averageBytesAVX2
	bytes.offsetBands, bytes.offsetEdges = offsetByteBandsAVX2, offsetByteEdgesAVX2
	bytes.mixWeighted, bytes.fillPlane = mixWeightedAVX2[uint8], fillPlaneAVX2[uint8]
	return bytes
}()

// wordVectors has the vector functions for samples with more bits.
var wordVectors = func() kernels[uint16] {
	words := plainKernels[uint16]()
	words.addResidual, words.interpolate = addResidualWordsAVX2, interpolateWordsAVX2
	words.round, words.average = roundWordsAVX2, averageWordsAVX2
	words.offsetBands, words.offsetEdges = offsetWordBandsAVX2, offsetWordEdgesAVX2
	words.mixWeighted, words.fillPlane = mixWeightedAVX2[uint16], fillPlaneAVX2[uint16]
	return words
}()

// canRead tells if an area has complete vectors in all rows.
//
// Parameters:
//   - a: the area.
//   - width: the number of samples from the start of a row to the end of the last vector.
//   - height: the number of rows.
func canRead[P sample](a area[P], width, height int) bool {
	return len(a.pix) >= (height-1)*a.stride+width
}

// addResidualBytesAVX2 is [addResidual] with vectors.
//
// Parameters: refer to addResidual.
func addResidualBytesAVX2(dst area[uint8], residual *[32 * 32]int16, size int, _ int32) {
	if size < 16 {
		for y := range size {
			row := dst.pix[y*dst.stride:]
			var before vec.Uint64x2
			if size == 4 {
				before = before.SetElem(0, uint64(binary.LittleEndian.Uint32(row)))
			} else {
				before = before.SetElem(0, binary.LittleEndian.Uint64(row))
			}
			sum := before.AsUint8x16().ExtendLo8ToUint16().BitsToInt16().AddSaturated(vec.LoadInt16x8(residual[y*size:]))
			sum = sum.Max(vec.Int16x8{}).Min(vec.BroadcastInt16x8(255))
			bytes := sum.AsUint8x16().PermuteOrZero(vec.LoadInt8x16Array(&pixels.LowBytes))
			pixels.StoreFewBytes(row, bytes, size)
		}
		return
	}
	for y := range size {
		row, in := dst.pix[y*dst.stride:][:size], residual[y*size:][:size]
		for x := 0; x+16 <= size; x += 16 {
			before := vec.LoadUint8x16(row[x:]).ExtendToUint16().BitsToInt16()
			pixels.LimitToBytes(before.AddSaturated(vec.LoadInt16x16(in[x:]))).Store(row[x:])
		}
	}
	vec.ClearUpperHalves()
}

// addResidualWordsAVX2 is [addResidual] with vectors.
//
// Parameters: refer to addResidual.
func addResidualWordsAVX2(dst area[uint16], residual *[32 * 32]int16, size int, most int32) {
	if size < 16 {
		limit := vec.BroadcastInt16x8(int16(most))
		for y := range size {
			row, in := pixels.Signed(dst.pix[y*dst.stride:]), residual[y*size:]
			if size == 4 {
				before := vec.Int64x2{}.SetElem(0, *(*int64)(unsafe.Pointer(&row[:4][0]))).AsInt16x8()
				sum := before.AddSaturated(vec.LoadInt16x8(in)).Max(vec.Int16x8{}).Min(limit)
				*(*int64)(unsafe.Pointer(&row[0])) = sum.AsInt64x2().GetElem(0)
				continue
			}
			vec.LoadInt16x8(row).AddSaturated(vec.LoadInt16x8(in)).Max(vec.Int16x8{}).Min(limit).Store(row)
		}
		return
	}
	limit := vec.BroadcastInt16x16(int16(most))
	for y := range size {
		row, in := dst.pix[y*dst.stride:][:size], residual[y*size:][:size]
		for x := 0; x+16 <= size; x += 16 {
			before := vec.LoadUint16x16(row[x:]).BitsToInt16()
			pixels.LimitWords(before.AddSaturated(vec.LoadInt16x16(in[x:])), limit).Store(row[x:])
		}
	}
	vec.ClearUpperHalves()
}

// rounding changes the sum of predicted blocks to samples. The multiplication removes the low bits.
type rounding struct{ half, factor vec.Int16x16 }

// newRounding prepares the vectors.
//
// Parameters:
//   - shift: the number of low bits that are not necessary, from 2 to 15.
func newRounding(shift uint) rounding {
	return rounding{vec.BroadcastInt16x16(1 << shift >> 1), vec.BroadcastInt16x16(1 << (16 - shift))}
}

// apply calculates the values.
//
// Parameters:
//   - v: the sums.
func (r *rounding) apply(v vec.Int16x16) vec.Int16x16 {
	return v.AddSaturated(r.half).MulHigh(r.factor)
}

// roundBytesAVX2 is [roundBlock] with vectors.
//
// Parameters: refer to roundBlock.
func roundBytesAVX2(dst area[uint8], src *predicted, width, height int, shift uint, _ int32) {
	r := newRounding(shift)
	for y := range height {
		out, in := dst.pix[y*dst.stride:], src[y*partStride:][:partStride]
		for x := 0; x < width; x += 16 {
			pixels.StoreFewBytes(out[x:], pixels.LimitToBytes(r.apply(vec.LoadInt16x16(in[x:]))), width-x)
		}
	}
	vec.ClearUpperHalves()
}

// roundWordsAVX2 is [roundBlock] with vectors.
//
// Parameters: refer to roundBlock.
func roundWordsAVX2(dst area[uint16], src *predicted, width, height int, shift uint, most int32) {
	r, limit := newRounding(shift), vec.BroadcastInt16x16(int16(most))
	for y := range height {
		out, in := dst.pix[y*dst.stride:], src[y*partStride:][:partStride]
		for x := 0; x < width; x += 16 {
			pixels.StoreWords(out[x:], pixels.LimitWords(r.apply(vec.LoadInt16x16(in[x:])), limit), width-x)
		}
	}
	vec.ClearUpperHalves()
}

// averageBytesAVX2 is [averageBlocks] with vectors.
//
// Parameters: refer to averageBlocks.
func averageBytesAVX2(dst area[uint8], a, b *predicted, width, height int, shift uint, _ int32) {
	r := newRounding(shift)
	for y := range height {
		out, first, second := dst.pix[y*dst.stride:], a[y*partStride:][:partStride], b[y*partStride:][:partStride]
		for x := 0; x < width; x += 16 {
			sum := vec.LoadInt16x16(first[x:]).AddSaturated(vec.LoadInt16x16(second[x:]))
			pixels.StoreFewBytes(out[x:], pixels.LimitToBytes(r.apply(sum)), width-x)
		}
	}
	vec.ClearUpperHalves()
}

// averageWordsAVX2 is [averageBlocks] with vectors.
//
// Parameters: refer to averageBlocks.
func averageWordsAVX2(dst area[uint16], a, b *predicted, width, height int, shift uint, most int32) {
	r, limit := newRounding(shift), vec.BroadcastInt16x16(int16(most))
	for y := range height {
		out, first, second := dst.pix[y*dst.stride:], a[y*partStride:][:partStride], b[y*partStride:][:partStride]
		for x := 0; x < width; x += 16 {
			sum := vec.LoadInt16x16(first[x:]).AddSaturated(vec.LoadInt16x16(second[x:]))
			pixels.StoreWords(out[x:], pixels.LimitWords(r.apply(sum), limit), width-x)
		}
	}
	vec.ClearUpperHalves()
}

// storeSamples limits values to the range of a sample and writes them.
//
// Parameters:
//   - dst: the output.
//   - v: the values.
//   - limit: the largest value of a sample.
//   - width: the number of samples. If it is larger than 16, the function writes 16 samples.
func storeSamples[P sample](dst []P, v, limit vec.Int16x16, width int) {
	first := unsafe.Pointer(unsafe.SliceData(dst))
	if unsafe.Sizeof(P(0)) == 1 {
		pixels.StoreFewBytes(unsafe.Slice((*uint8)(first), len(dst)), pixels.LimitToBytes(v), width)
	} else {
		pixels.StoreWords(unsafe.Slice((*uint16)(first), len(dst)), pixels.LimitWords(v, limit), width)
	}
}

// mixWeightedAVX2 is [mixWeighted] with vectors.
//
// Parameters: refer to mixWeighted.
func mixWeightedAVX2[P sample](dst area[P], a, b *predicted, width, height int, w pairWeights, most int32) {
	factors := vec.BroadcastInt32x8(pixels.JoinFactors(int16(w.first), int16(w.second))).AsInt16x16()
	offset, unused, limit := vec.BroadcastInt32x8(w.offset), vec.BroadcastUint32x8(uint32(w.shift)), vec.BroadcastInt16x16(int16(most))
	for y := range height {
		out, first, second := dst.pix[y*dst.stride:], a[y*partStride:][:partStride], b[y*partStride:][:partStride]
		for x := 0; x < width; x += 16 {
			v, other := vec.LoadInt16x16(first[x:]), vec.LoadInt16x16(second[x:])
			low := v.InterleaveLoGrouped(other).DotProductPairs(factors).Add(offset).ShiftRight(unused)
			high := v.InterleaveHiGrouped(other).DotProductPairs(factors).Add(offset).ShiftRight(unused)
			storeSamples(out[x:], low.SaturateToInt16ConcatGrouped(high), limit, width-x)
		}
	}
	vec.ClearUpperHalves()
}

// columnNumbers has the numbers of the columns, from 1.
var columnNumbers = [32]int16{
	1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20, 21, 22, 23, 24, 25, 26, 27, 28, 29, 30, 31, 32,
}

// fillPlaneAVX2 is [fillPlane] with vectors.
//
// Parameters: refer to fillPlane.
func fillPlaneAVX2[P sample](dst area[P], b *border[P], bits uint) {
	size := 1 << bits
	n, half, unused := vec.BroadcastInt16x16(int16(size)), vec.BroadcastInt32x8(int32(size)), vec.BroadcastUint32x8(uint32(bits+1))
	right, below := int16(b[corner+1+size]), int16(b[corner-1-size])
	limit := vec.BroadcastInt16x16(math.MaxInt16)
	for x := 0; x < size; x += 16 {
		// The function calculates left*(size-column) + right*column + above*(size-row) + below*row.
		columns := vec.LoadInt16x16(columnNumbers[x:])
		low, high := n.Sub(columns).InterleaveLoGrouped(columns), n.Sub(columns).InterleaveHiGrouped(columns)
		above, corners := loadSamples(b[corner+1+x:]), vec.BroadcastInt16x16(below)
		aboveLow, aboveHigh := above.InterleaveLoGrouped(corners), above.InterleaveHiGrouped(corners)
		for y := range size {
			sides := vec.BroadcastInt32x8(pixels.JoinFactors(int16(b[corner-1-y]), right)).AsInt16x16()
			rows := vec.BroadcastInt32x8(pixels.JoinFactors(int16(size-1-y), int16(y+1))).AsInt16x16()
			first := low.DotProductPairs(sides).Add(aboveLow.DotProductPairs(rows)).Add(half).ShiftRight(unused)
			second := high.DotProductPairs(sides).Add(aboveHigh.DotProductPairs(rows)).Add(half).ShiftRight(unused)
			storeSamples(dst.pix[y*dst.stride+x:], first.SaturateToInt16ConcatGrouped(second), limit, size-x)
		}
	}
	vec.ClearUpperHalves()
}

// loadSamples reads 16 samples.
//
// Parameters:
//   - src: the samples.
func loadSamples[P sample](src []P) vec.Int16x16 {
	first := unsafe.Pointer(unsafe.SliceData(src))
	if unsafe.Sizeof(P(0)) == 1 {
		return vec.LoadUint8x16(unsafe.Slice((*uint8)(first), len(src))).ExtendToUint16().BitsToInt16()
	}
	return vec.LoadUint16x16(unsafe.Slice((*uint16)(first), len(src))).BitsToInt16()
}

// roundUp returns the width of a block in complete vectors of 16 values.
//
// Parameters:
//   - width: the width.
func roundUp(width int) int { return (width + 15) &^ 15 }

// interpolateBytesAVX2 is an [interpolateFunc] with vectors.
//
// Parameters: refer to interpolateFunc.
func interpolateBytesAVX2(dst *predicted, src area[uint8], width, height int, filterX, filterY *[8]int8, depth uint, rows *filteredRows) {
	total := height + marginBefore + marginAfter
	if !canRead(src, roundUp(width)+8, total) {
		interpolate(dst, src, width, height, filterX, filterY, depth, rows)
		return
	}
	switch {
	case filterX == nil && filterY == nil:
		for y := range height {
			in, out := src.pix[(y+marginBefore)*src.stride+marginBefore:], dst[y*partStride:][:partStride]
			for x := 0; x < width; x += 16 {
				vec.LoadUint8x16(in[x:]).ExtendToUint16().ShiftAllLeft(6).BitsToInt16().Store(out[x:])
			}
		}
	case filterY == nil:
		filterByteRows(dst[:], area[uint8]{src.pix[marginBefore*src.stride:], src.stride}, width, height, filterX)
	case filterX == nil:
		filterByteColumns(dst, area[uint8]{src.pix[marginBefore:], src.stride}, width, height, filterY)
	default:
		filterByteRows(rows[:], src, width, total, filterX)
		filterWords(dst[:], rows[:], partStride, partStride, width, height, filterY, 6)
	}
	vec.ClearUpperHalves()
}

// interpolateWordsAVX2 is an [interpolateFunc] with vectors.
//
// Parameters: refer to interpolateFunc.
func interpolateWordsAVX2(dst *predicted, src area[uint16], width, height int, filterX, filterY *[8]int8, depth uint, rows *filteredRows) {
	total := height + marginBefore + marginAfter
	if !canRead(src, roundUp(width)+8, total) {
		interpolate(dst, src, width, height, filterX, filterY, depth, rows)
		return
	}
	pix := pixels.Signed(src.pix)
	switch {
	case filterX == nil && filterY == nil:
		factor := vec.BroadcastInt16x16(1 << (14 - depth))
		for y := range height {
			in, out := pix[(y+marginBefore)*src.stride+marginBefore:], dst[y*partStride:][:partStride]
			for x := 0; x < width; x += 16 {
				vec.LoadInt16x16(in[x:]).Mul(factor).Store(out[x:])
			}
		}
	case filterY == nil:
		filterWords(dst[:], pix[marginBefore*src.stride:], src.stride, 1, width, height, filterX, depth-8)
	case filterX == nil:
		filterWords(dst[:], pix[marginBefore:], src.stride, src.stride, width, height, filterY, depth-8)
	default:
		filterWords(rows[:], pix, src.stride, 1, width, total, filterX, depth-8)
		filterWords(dst[:], rows[:], partStride, partStride, width, height, filterY, 6)
	}
	vec.ClearUpperHalves()
}

// isShort tells if a filter uses only the four samples in the middle.
//
// Parameters:
//   - f: the filter.
func isShort(f *[8]int8) bool { return f[0]|f[1]|f[6]|f[7] == 0 }

// tapPairs returns the factors of a filter for the samples 2i and 2i+1.
//
// Parameters:
//   - f: the filter.
//   - i: the number of the pair.
func tapPairs(f *[8]int8, i int) vec.Int8x32 {
	return vec.BroadcastInt16x16(int16(f[2*i])&0xFF | int16(f[2*i+1])<<8).AsInt8x32()
}

// pairBytes has the positions of the samples 0 and 1, 1 and 2, and so on, in each half of a vector.
var pairBytes = [32]int8{
	0, 1, 1, 2, 2, 3, 3, 4, 4, 5, 5, 6, 6, 7, 7, 8, 0, 1, 1, 2, 2, 3, 3, 4, 4, 5, 5, 6, 6, 7, 7, 8,
}

// filterByteRows applies a horizontal filter to samples of 8 bits.
//
// Parameters:
//   - dst: the output. The distance between two rows is [partStride].
//   - src: the samples, from the first one that the filter uses.
//   - width, height: the size of the output.
//   - f: the filter.
func filterByteRows(dst []int16, src area[uint8], width, height int, f *[8]int8) {
	f0, f1, f2, f3 := tapPairs(f, 0), tapPairs(f, 1), tapPairs(f, 2), tapPairs(f, 3)
	short := isShort(f)
	first := vec.LoadInt8x32Array(&pairBytes)
	second := first.Add(vec.BroadcastInt8x32(2))
	third := second.Add(vec.BroadcastInt8x32(2))
	fourth := third.Add(vec.BroadcastInt8x32(2))
	for y := range height {
		in, out := src.pix[y*src.stride:], dst[y*partStride:][:partStride]
		for x := 0; x < width; x += 16 {
			// Each half of the vector has the samples for 8 columns.
			v := vec.Uint8x32{}.SetLo(vec.LoadUint8x16(in[x:])).SetHi(vec.LoadUint8x16(in[x+8:]))
			sum := v.PermuteOrZeroGrouped(second).DotProductPairsSaturated(f1)
			sum = sum.Add(v.PermuteOrZeroGrouped(third).DotProductPairsSaturated(f2))
			if !short {
				sum = sum.Add(v.PermuteOrZeroGrouped(first).DotProductPairsSaturated(f0))
				sum = sum.Add(v.PermuteOrZeroGrouped(fourth).DotProductPairsSaturated(f3))
			}
			sum.Store(out[x:])
		}
	}
}

// joinHalves has the positions that take one byte of each half of a small vector in turn.
var joinHalves = [32]int8{
	0, 8, 1, 9, 2, 10, 3, 11, 4, 12, 5, 13, 6, 14, 7, 15, 0, 8, 1, 9, 2, 10, 3, 11, 4, 12, 5, 13, 6, 14, 7, 15,
}

// filterByteColumns applies a vertical filter to samples of 8 bits. Each pair of rows is for some rows of the output.
//
// Parameters:
//   - dst, width, height, f: refer to [filterByteRows].
//   - src: the samples, from the first row that the filter uses.
func filterByteColumns(dst *predicted, src area[uint8], width, height int, f *[8]int8) {
	f0, f1, f2, f3 := tapPairs(f, 0), tapPairs(f, 1), tapPairs(f, 2), tapPairs(f, 3)
	short := isShort(f)
	order := vec.LoadInt8x32Array(&joinHalves)
	for x := 0; x < width; x += 16 {
		// pair joins row y and the subsequent row. It loads each row two times, because a copy of a small vector between registers is
		// slow while the large vectors are in use.
		pair := func(y int) vec.Uint8x32 {
			first := vec.LoadUint8x16(src.pix[y*src.stride+x:]).AsUint64x2()
			second := vec.LoadUint8x16(src.pix[(y+1)*src.stride+x:]).AsUint64x2()
			v := vec.Uint64x4{}.SetLo(first.InterleaveLo(second)).SetHi(first.InterleaveHi(second))
			return v.AsUint8x32().PermuteOrZeroGrouped(order)
		}
		if short {
			p2, p3 := pair(2), pair(3)
			for y := range height {
				p4 := pair(y + 4)
				sum := p2.DotProductPairsSaturated(f1).Add(p4.DotProductPairsSaturated(f2))
				sum.Store(dst[y*partStride+x:])
				p2, p3 = p3, p4
			}
			continue
		}
		p0, p1, p2, p3, p4, p5 := pair(0), pair(1), pair(2), pair(3), pair(4), pair(5)
		for y := range height {
			p6 := pair(y + 6)
			sum := p0.DotProductPairsSaturated(f0).Add(p2.DotProductPairsSaturated(f1))
			sum = sum.Add(p4.DotProductPairsSaturated(f2)).Add(p6.DotProductPairsSaturated(f3))
			sum.Store(dst[y*partStride+x:])
			p0, p1, p2, p3, p4, p5 = p1, p2, p3, p4, p5, p6
		}
	}
}

// wordPairs returns the factors of a filter for the values 2i and 2i+1.
//
// Parameters:
//   - f, i: refer to [tapPairs].
func wordPairs(f *[8]int8, i int) vec.Int16x16 {
	return vec.BroadcastInt32x8(pixels.JoinFactors(int16(f[2*i]), int16(f[2*i+1]))).AsInt16x16()
}

// filterWords applies a filter to values of 16 bits.
//
// Parameters:
//   - dst, width, height, f: refer to [filterByteRows].
//   - src: the values, from the first one that the filter uses.
//   - stride: the distance between two rows of src.
//   - step: the distance between two values for the filter.
//   - shift: the number of low bits that are not necessary.
func filterWords(dst, src []int16, stride, step, width, height int, f *[8]int8, shift uint) {
	f0, f1, f2, f3 := wordPairs(f, 0), wordPairs(f, 1), wordPairs(f, 2), wordPairs(f, 3)
	unused := vec.BroadcastUint32x8(uint32(shift))
	short := isShort(f)
	for y := range height {
		out := dst[y*partStride:][:partStride]
		for x := 0; x < width; x += 16 {
			at := y*stride + x
			a, b := vec.LoadInt16x16(src[at+2*step:]), vec.LoadInt16x16(src[at+3*step:])
			low, high := a.InterleaveLoGrouped(b).DotProductPairs(f1), a.InterleaveHiGrouped(b).DotProductPairs(f1)
			a, b = vec.LoadInt16x16(src[at+4*step:]), vec.LoadInt16x16(src[at+5*step:])
			low, high = low.Add(a.InterleaveLoGrouped(b).DotProductPairs(f2)), high.Add(a.InterleaveHiGrouped(b).DotProductPairs(f2))
			if !short {
				a, b = vec.LoadInt16x16(src[at:]), vec.LoadInt16x16(src[at+step:])
				low, high = low.Add(a.InterleaveLoGrouped(b).DotProductPairs(f0)), high.Add(a.InterleaveHiGrouped(b).DotProductPairs(f0))
				a, b = vec.LoadInt16x16(src[at+6*step:]), vec.LoadInt16x16(src[at+7*step:])
				low, high = low.Add(a.InterleaveLoGrouped(b).DotProductPairs(f3)), high.Add(a.InterleaveHiGrouped(b).DotProductPairs(f3))
			}
			low.ShiftRight(unused).SaturateToInt16ConcatGrouped(high.ShiftRight(unused)).Store(out[x:])
		}
	}
}

// byteTable makes a table for a lookup in each half of a vector.
//
// Parameters:
//   - values: a maximum of 16 values.
func byteTable(values []int16) vec.Uint8x32 {
	var table [32]uint8
	for i, v := range values {
		table[i], table[16+i] = uint8(v), uint8(v)
	}
	return vec.LoadUint8x32Array(&table)
}

// addToBytes adds values with a sign to samples.
//
// Parameters:
//   - v: the samples.
//   - change: the values.
func addToBytes(v, change vec.Uint8x32) vec.Uint8x32 {
	// A sample without its half range is a number with a sign. Then the result has the correct limits.
	middle := vec.BroadcastUint8x32(128)
	return v.Xor(middle).BitsToInt8().AddSaturated(change.BitsToInt8()).ToBits().Xor(middle)
}

// offsetByteBandsAVX2 is [offsetBands] with vectors.
//
// Parameters: refer to offsetBands.
func offsetByteBandsAVX2(dst, src area[uint8], width, height int, bands *[32]int16, depth uint) {
	if !canRead(src, (width+31)&^31, height) {
		offsetBands(dst, src, width, height, bands, depth)
		return
	}
	lower, upper := byteTable(bands[:16]), byteTable(bands[16:])
	// An index with the highest bit gives zero.
	addLower, subUpper := vec.BroadcastUint8x32(0x70), vec.BroadcastUint8x32(16)
	bits := vec.BroadcastUint8x32(31)
	for y := range height {
		out, in := dst.pix[y*dst.stride:], src.pix[y*src.stride:]
		for x := 0; x < width; x += 32 {
			v := vec.LoadUint8x32(in[x:])
			band := v.AsUint16x16().ShiftAllRight(3).AsUint8x32().And(bits)
			change := lower.PermuteOrZeroGrouped(band.Add(addLower).BitsToInt8())
			change = change.Or(upper.PermuteOrZeroGrouped(band.Sub(subUpper).BitsToInt8()))
			pixels.StoreBytes(out[x:], addToBytes(v, change), width-x)
		}
	}
	vec.ClearUpperHalves()
}

// offsetByteEdgesAVX2 is [offsetEdges] with vectors.
//
// Parameters: refer to offsetEdges.
func offsetByteEdgesAVX2(dst, src area[uint8], width, height, step int, values *[5]int16, most int32) {
	if !canRead(src, (width+31)&^31+2, height+2) {
		offsetEdges(dst, src, width, height, step, values, most)
		return
	}
	table, two := byteTable(values[:]), vec.BroadcastUint8x32(2)
	for y := range height {
		start := (y+1)*src.stride + 1
		out, in, first, second := dst.pix[y*dst.stride:], src.pix[start:], src.pix[start+step:], src.pix[start-step:]
		for x := 0; x < width; x += 32 {
			v := vec.LoadUint8x32(in[x:])
			a, b := vec.LoadUint8x32(first[x:]), vec.LoadUint8x32(second[x:])
			// A mask is -1, thus the difference of two masks is 1 if the sample is larger, and -1 if it is smaller.
			kind := two.Add(isSame(v.Min(a), v)).Sub(isSame(v.Max(a), v)).Add(isSame(v.Min(b), v)).Sub(isSame(v.Max(b), v))
			pixels.StoreBytes(out[x:], addToBytes(v, table.PermuteOrZeroGrouped(kind.BitsToInt8())), width-x)
		}
	}
	vec.ClearUpperHalves()
}

// isSame returns a mask that shows which bytes are the same.
//
// Parameters:
//   - a, b: the vectors.
func isSame(a, b vec.Uint8x32) vec.Uint8x32 { return a.Equal(b).ToInt8x32().ToBits() }

// offsetWordBandsAVX2 is [offsetBands] with vectors.
//
// Parameters: refer to offsetBands.
func offsetWordBandsAVX2(dst, src area[uint16], width, height int, bands *[32]int16, depth uint) {
	if !canRead(src, roundUp(width), height) {
		offsetBands(dst, src, width, height, bands, depth)
		return
	}
	lower, upper := byteTable(bands[:16]), byteTable(bands[16:])
	// The lower byte of each index has the highest bit, thus the result is in the upper byte.
	addLower, addUpper := vec.BroadcastUint16x16(0x7080), vec.BroadcastUint16x16(0xF080)
	factor, most := vec.BroadcastUint16x16(1<<(21-depth)), vec.BroadcastInt16x16(1<<depth-1)
	for y := range height {
		out, in := dst.pix[y*dst.stride:], src.pix[y*src.stride:]
		for x := 0; x < width; x += 16 {
			v := vec.LoadUint16x16(in[x:])
			band := v.MulHigh(factor).ShiftAllLeft(8)
			change := lower.PermuteOrZeroGrouped(band.Add(addLower).AsInt8x32())
			change = change.Or(upper.PermuteOrZeroGrouped(band.Add(addUpper).AsInt8x32()))
			pixels.StoreWords(out[x:], pixels.LimitWords(v.BitsToInt16().Add(change.AsInt16x16().ShiftAllRight(8)), most), width-x)
		}
	}
	vec.ClearUpperHalves()
}

// offsetWordEdgesAVX2 is [offsetEdges] with vectors.
//
// Parameters: refer to offsetEdges.
func offsetWordEdgesAVX2(dst, src area[uint16], width, height, step int, values *[5]int16, most int32) {
	if !canRead(src, roundUp(width)+2, height+2) {
		offsetEdges(dst, src, width, height, step, values, most)
		return
	}
	table, two, limit := byteTable(values[:]), vec.BroadcastInt16x16(2), vec.BroadcastInt16x16(int16(most))
	upperByte := vec.BroadcastInt16x16(0x80)
	for y := range height {
		start := (y+1)*src.stride + 1
		out, in, first, second := dst.pix[y*dst.stride:], pixels.Signed(src.pix[start:]), pixels.Signed(src.pix[start+step:]), pixels.Signed(src.pix[start-step:])
		for x := 0; x < width; x += 16 {
			v := vec.LoadInt16x16(in[x:])
			a, b := vec.LoadInt16x16(first[x:]), vec.LoadInt16x16(second[x:])
			kind := two.Add(a.Greater(v).ToInt16x16()).Sub(v.Greater(a).ToInt16x16())
			kind = kind.Add(b.Greater(v).ToInt16x16()).Sub(v.Greater(b).ToInt16x16())
			change := table.PermuteOrZeroGrouped(kind.ShiftAllLeft(8).Or(upperByte).AsInt8x32()).AsInt16x16().ShiftAllRight(8)
			pixels.StoreWords(out[x:], pixels.LimitWords(v.Add(change), limit), width-x)
		}
	}
	vec.ClearUpperHalves()
}
