// HEVC inverse transforms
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

package hevc

import "github.com/avsuite-go/ffmpeg/internal/kernel"

// transformFunc does the inverse transform of a block in its memory.
//
// Parameters:
//   - block: the coefficients, and then the residual. There is no space between the rows.
//   - bits: the logarithm of the size.
//   - reach: a multiple of 4. The rows of a column can have coefficients up to reach less the first column of its group of four.
//   - shift: the number of low bits that the second pass removes.
//   - memory: temporary memory.
type transformFunc func(block *[32 * 32]int16, bits uint, reach int, shift uint, memory *transformMemory)

// transformMemory is the temporary memory of a transform with vectors.
type transformMemory struct {
	turned [32 * 32]int16 // The block with its rows as columns.
	pairs  [16 * 16]int16 // The coefficients of the rows of a pair, in turn.
	sums   [32 * 16]int32 // The sums for the rows.
}

// transformKernels has the inverse transforms.
var transformKernels = kernel.New[transformFunc](invertTransform)

// clip16 changes a number to the nearest value of 16 bits.
//
// Parameters:
//   - v: the number.
func clip16(v int32) int16 { return int16(min(max(v, -32768), 32767)) }

// fillValue gives all elements of a residual the same value.
//
// Parameters:
//   - list: the residual.
//   - value: the value.
func fillValue(list []int16, value int16) {
	for i := range list {
		list[i] = value
	}
}

// scaleSkipped changes the size of the coefficients in a block without a transform.
//
// Parameters:
//   - list: the coefficients.
//   - shift: the number of low bits that are not necessary. It can be negative.
func scaleSkipped(list []int16, shift int) {
	switch {
	case shift > 0:
		half := int32(1) << uint(shift-1)
		for i, v := range list {
			list[i] = int16((int32(v) + half) >> uint(shift))
		}
	case shift < 0:
		for i, v := range list {
			list[i] = v << uint(-shift)
		}
	}
}

// sumDifferences adds each value of a residual to the subsequent value.
//
// Parameters:
//   - list: the residual.
//   - size: the number of rows.
//   - rows: true if the subsequent value is in the row below.
func sumDifferences(list []int16, size int, rows bool) {
	if rows {
		for i := size; i < size*size; i++ {
			list[i] += list[i-size]
		}
		return
	}
	for i := range list {
		if i%size != 0 {
			list[i] += list[i-1]
		}
	}
}

// invertSine does the inverse transform for the smallest blocks of luma without motion.
//
// Parameters:
//   - block: the coefficients, and then the residual.
//   - shift: the number of low bits that the second pass removes.
func invertSine(block []int16, shift uint) {
	pass := func(start, step int, shift uint) {
		a, b := int32(block[start]), int32(block[start+step])
		c, d := int32(block[start+2*step]), int32(block[start+3*step])
		half := int32(1) << (shift - 1)
		block[start] = clip16((29*(a+c) + 55*(c+d) + 74*b + half) >> shift)
		block[start+step] = clip16((55*(a-d) - 29*(c+d) + 74*b + half) >> shift)
		block[start+2*step] = clip16((74*(a-c+d) + half) >> shift)
		block[start+3*step] = clip16((55*(a+c) + 29*(a-d) - 74*b + half) >> shift)
	}
	block = block[:16]
	for i := range 4 {
		pass(i, 4, 7)
	}
	for i := range 4 {
		pass(4*i, 1, shift)
	}
}

// invertTransform is a [transformFunc].
//
// Parameters:
//   - block, bits, reach, shift: refer to [transformFunc].
func invertTransform(block *[32 * 32]int16, bits uint, reach int, shift uint, _ *transformMemory) {
	size := 1 << bits
	for x := range min(reach, size) {
		invertLine(block[x:], size, bits, reach-x&^3, 7)
	}
	for y := range size {
		invertLine(block[y<<bits:], 1, bits, reach, shift)
	}
}

// invertLine does the inverse transform of a row or a column.
//
// Parameters:
//   - line: the coefficients, and then the output.
//   - step: the distance between two elements.
//   - bits: the logarithm of the number of elements.
//   - count: the number of elements that can have a value.
//   - shift: the number of low bits that are not necessary.
func invertLine(line []int16, step int, bits uint, count int, shift uint) {
	size := 1 << bits
	var sums [32]int32
	invertPart(line, step, size, min(count, size), &sums)
	half := int32(1) << (shift - 1)
	for i := range size {
		line[i*step] = clip16((sums[i] + half) >> shift)
	}
}

// invertPart calculates the sums for the elements of a line. It calls itself for the elements with an even number.
//
// Parameters:
//   - line: the coefficients.
//   - step: the distance between two elements.
//   - size: the number of elements.
//   - count: the number of elements that can have a value.
//   - sums: the output.
func invertPart(line []int16, step, size, count int, sums *[32]int32) {
	if size == 1 {
		sums[0] = 64 * int32(line[0])
		return
	}
	half := size / 2
	invertPart(line, 2*step, half, (count+1)/2, sums)
	var odd [16]int32
	for j := 1; j < count; j += 2 {
		v := int32(line[j*step])
		if v == 0 {
			continue
		}
		factors := &transformMatrix[j*(32/size)]
		for i := range half {
			odd[i&15] += int32(factors[i&31]) * v
		}
	}
	for i := range half {
		sums[size-1-i] = sums[i] - odd[i]
		sums[i] += odd[i]
	}
}
