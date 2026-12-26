// Vector code for the transforms of the HEVC decoder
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

//go:build goexperiment.simd

package hevc

import "simd/archsimd"

// pairFactors has the factors for two rows of coefficients. The first index is the logarithm of the size less 2. The second index is
// the pair: pair p has the rows 4p+1 and 4p+3 of that size. The third index is the row of the output.
var pairFactors [4][8][16]int32

func init() {
	for level := range pairFactors {
		step := 8 >> level
		for p := range 2 << level / 2 {
			for i := range 2 << level {
				a, b := transformMatrix[(4*p+1)*step][i], transformMatrix[(4*p+3)*step][i]
				pairFactors[level][p][i] = joinFactors(int16(a), int16(b))
			}
		}
	}
}

// joinFactors makes the element of a vector for the function DotProductPairs.
//
// Parameters:
//   - a, b: the factors.
func joinFactors(a, b int16) int32 { return int32(uint16(a)) | int32(b)<<16 }

// invertTransformAVX2 is a [transformFunc] with vectors.
//
// Parameters:
//   - block, bits, reach, shift, memory: refer to [transformFunc].
func invertTransformAVX2(block *[32 * 32]int16, bits uint, reach int, shift uint, memory *transformMemory) {
	if bits == 2 {
		invertSmall(block, shift)
		return
	}
	size := 1 << bits
	for x := 0; x < min(reach, size); x += 16 {
		invertColumns(block, x, bits, min(reach-x, size), 7, memory)
	}
	reach = min(reach, size)
	flip(&memory.turned, block, size, reach)
	for x := 0; x < size; x += 16 {
		invertColumns(&memory.turned, x, bits, reach, shift, memory)
	}
	flip(block, &memory.turned, size, size)
	archsimd.ClearAVXUpperBits()
}

// invertSmall does the inverse transform of a block with 4 rows.
//
// Parameters:
//   - block: the coefficients, and then the residual.
//   - shift: the number of low bits that the second pass removes.
func invertSmall(block *[32 * 32]int16, shift uint) {
	sum := archsimd.BroadcastInt32x4(joinFactors(64, 64)).AsInt16x8()
	difference := archsimd.BroadcastInt32x4(joinFactors(64, -64)).AsInt16x8()
	odd := archsimd.BroadcastInt32x4(joinFactors(83, 36)).AsInt16x8()
	oddDifference := archsimd.BroadcastInt32x4(joinFactors(36, -83)).AsInt16x8()
	// Each vector has two rows.
	a, b := archsimd.LoadInt16x8(block[:]), archsimd.LoadInt16x8(block[8:])
	for _, shift := range [2]uint{7, shift} {
		half, unused := archsimd.BroadcastInt32x4(1<<(shift-1)), archsimd.BroadcastUint32x4(uint32(shift))
		even, other := a.InterleaveLo(b), a.InterleaveHi(b)
		e0, e1 := even.DotProductPairs(sum).Add(half), even.DotProductPairs(difference).Add(half)
		o0, o1 := other.DotProductPairs(odd), other.DotProductPairs(oddDifference)
		a = e0.Add(o0).ShiftRight(unused).SaturateToInt16Concat(e1.Add(o1).ShiftRight(unused))
		b = e1.Sub(o1).ShiftRight(unused).SaturateToInt16Concat(e0.Sub(o0).ShiftRight(unused))
		// The columns become the rows.
		low, high := a.InterleaveLo(b), a.InterleaveHi(b)
		a, b = low.InterleaveLo(high), low.InterleaveHi(high)
	}
	a.Store(block[:])
	b.Store(block[8:])
}

// invertColumns does the inverse transform of 16 columns, or of 8 columns if the block has that size.
//
// Parameters:
//   - block: the coefficients, and then the output.
//   - x: the first column.
//   - bits: the logarithm of the size.
//   - count: the number of rows that can have a coefficient.
//   - shift: the number of low bits that are not necessary.
//   - memory: temporary memory.
func invertColumns(block *[32 * 32]int16, x int, bits uint, count int, shift uint, memory *transformMemory) {
	size := 1 << bits
	// join puts the coefficients of two rows in turn.
	join := func(first, second int) (low, high archsimd.Int16x16) {
		var b archsimd.Int16x16
		if second < count {
			b = archsimd.LoadInt16x16(block[second<<bits+x:])
		}
		a := archsimd.LoadInt16x16(block[first<<bits+x:])
		return a.InterleaveLoGrouped(b), a.InterleaveHiGrouped(b)
	}
	sums := &memory.sums
	low, high := join(0, size/2)
	for i, second := range [2]int16{64, -64} {
		factors := archsimd.BroadcastInt32x8(joinFactors(64, second)).AsInt16x16()
		low.DotProductPairs(factors).Store(sums[16*i:])
		high.DotProductPairs(factors).Store(sums[16*i+8:])
	}
	half, unused := archsimd.BroadcastInt32x8(1<<(shift-1)), archsimd.BroadcastUint32x8(uint32(shift))
	// Each level uses the sums of the previous level for the even rows and adds the odd rows.
	for level := uint(2); level <= bits; level++ {
		step, pairs := size>>level, 0
		for row := step; row < count; row += 4 * step {
			low, high := join(row, row+2*step)
			low.Store(memory.pairs[32*pairs:])
			high.Store(memory.pairs[32*pairs+16:])
			pairs++
		}
		factors := pairFactors[level-2][:pairs]
		last := 1<<level - 1
		for i := range 1 << (level - 1) {
			var oddLow, oddHigh archsimd.Int32x8
			for p := range factors {
				f := archsimd.BroadcastInt32x8(factors[p][i&15]).AsInt16x16()
				oddLow = oddLow.Add(archsimd.LoadInt16x16(memory.pairs[32*p:]).DotProductPairs(f))
				oddHigh = oddHigh.Add(archsimd.LoadInt16x16(memory.pairs[32*p+16:]).DotProductPairs(f))
			}
			low, high := archsimd.LoadInt32x8(sums[16*i:]), archsimd.LoadInt32x8(sums[16*i+8:])
			if level < bits {
				low.Sub(oddLow).Store(sums[16*(last-i):])
				high.Sub(oddHigh).Store(sums[16*(last-i)+8:])
				low.Add(oddLow).Store(sums[16*i:])
				high.Add(oddHigh).Store(sums[16*i+8:])
				continue
			}
			low, high = low.Add(half), high.Add(half)
			upper := low.Add(oddLow).ShiftRight(unused).SaturateToInt16ConcatGrouped(high.Add(oddHigh).ShiftRight(unused))
			lower := low.Sub(oddLow).ShiftRight(unused).SaturateToInt16ConcatGrouped(high.Sub(oddHigh).ShiftRight(unused))
			if size == 8 {
				upper.GetLo().Store(block[i<<bits:])
				lower.GetLo().Store(block[(last-i)<<bits:])
			} else {
				upper.Store(block[i<<bits+x:])
				lower.Store(block[(last-i)<<bits+x:])
			}
		}
	}
}

// flip makes the columns of a block the rows of the output.
//
// Parameters:
//   - dst: the output.
//   - src: the block.
//   - size: the size of the block. It is 8, 16 or 32.
//   - columns: the number of columns that are necessary.
func flip(dst, src *[32 * 32]int16, size, columns int) {
	for x := 0; x < columns; x += 8 {
		for y := 0; y < size; y += 16 {
			// Each vector has a part of row y+i and a part of row y+i+8.
			row := func(i int) archsimd.Int16x16 {
				v := archsimd.Int16x16{}.SetLo(archsimd.LoadInt16x8(src[(y+i)*size+x:]))
				if size == 8 {
					return v
				}
				return v.SetHi(archsimd.LoadInt16x8(src[(y+i+8)*size+x:]))
			}
			r0, r1, r2, r3, r4, r5, r6, r7 := row(0), row(1), row(2), row(3), row(4), row(5), row(6), row(7)
			r0, r4 = r0.InterleaveLoGrouped(r4), r0.InterleaveHiGrouped(r4)
			r1, r5 = r1.InterleaveLoGrouped(r5), r1.InterleaveHiGrouped(r5)
			r2, r6 = r2.InterleaveLoGrouped(r6), r2.InterleaveHiGrouped(r6)
			r3, r7 = r3.InterleaveLoGrouped(r7), r3.InterleaveHiGrouped(r7)
			r0, r2 = r0.InterleaveLoGrouped(r2), r0.InterleaveHiGrouped(r2)
			r1, r3 = r1.InterleaveLoGrouped(r3), r1.InterleaveHiGrouped(r3)
			r4, r6 = r4.InterleaveLoGrouped(r6), r4.InterleaveHiGrouped(r6)
			r5, r7 = r5.InterleaveLoGrouped(r7), r5.InterleaveHiGrouped(r7)
			store := func(i int, a, b archsimd.Int16x16) {
				first, second := a.InterleaveLoGrouped(b), a.InterleaveHiGrouped(b)
				if size == 8 {
					first.GetLo().Store(dst[(x+i)*size:])
					second.GetLo().Store(dst[(x+i+1)*size:])
					return
				}
				first.Store(dst[(x+i)*size+y:])
				second.Store(dst[(x+i+1)*size+y:])
			}
			store(0, r0, r1)
			store(2, r2, r3)
			store(4, r4, r5)
			store(6, r6, r7)
		}
	}
}
