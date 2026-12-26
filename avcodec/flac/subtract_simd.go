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

package flac

import (
	"simd"

	"github.com/avsuite-go/ffmpeg/internal/kernel"
)

func init() {
	hardware := !simd.Emulated()
	subtract16.Add("vector", subtract16Vector, hardware)
	sumZigzag.Add("vector", sumZigzagVector, hardware)
	sumDifferences.Add("vector", sumDifferencesVector, hardware)
}

// subtract16Vector calculates the predictions of several samples at the same time.
//
// Parameters: refer to [subtract].
func subtract16Vector(dst, src, filter []int32, shift int) {
	order, width := len(filter), simd.BroadcastInt32s(0).Len()
	copy(dst, src[:order])
	i := order
	for ; i+2*width <= len(src); i += 2 * width {
		past := src[i-order:][:order+2*width]
		var first, second simd.Int32s
		for j, c := range filter {
			f := simd.BroadcastInt32s(c)
			p := past[order-1-j:]
			first = first.Add(simd.LoadInt32s(p).Mul(f))
			second = second.Add(simd.LoadInt32s(p[width:]).Mul(f))
		}
		now := past[order:]
		simd.LoadInt32s(now).Sub(first.ShiftAllRight(uint64(shift))).Store(dst[i:])
		simd.LoadInt32s(now[width:]).Sub(second.ShiftAllRight(uint64(shift))).Store(dst[i+width:])
	}
	kernel.FinishVectors()
	subtract16Rest(dst, src, filter, shift, i)
}

// subtract16Rest calculates the last differences.
//
// Parameters:
//   - dst, src, filter, shift: refer to [subtract].
//   - i: the index of the first difference that is not complete.
func subtract16Rest(dst, src, filter []int32, shift, i int) {
	for ; i < len(src); i++ {
		dst[i] = src[i] - int32(predictSample(src, filter, i))>>shift
	}
}

// halves adds 32-bit unsigned numbers. It keeps the sums of the low and the high 16 bits, because the vectors have no
// function that makes 64-bit numbers. The sums are correct for up to 65536 vectors.
type halves struct{ low, high simd.Uint32s }

// add adds the numbers of a vector.
//
// Parameters:
//   - v: the vector.
func (h *halves) add(v simd.Uint32s) {
	h.low = h.low.Add(v.And(simd.BroadcastUint32s(0xffff)))
	h.high = h.high.Add(v.ShiftAllRight(16))
}

// total returns the sum of all the numbers.
func (h *halves) total() uint64 {
	var low, high [16]uint32
	h.low.Store(low[:])
	h.high.Store(high[:])
	sum := uint64(0)
	for i, v := range low {
		sum += uint64(v) + uint64(high[i])<<16
	}
	return sum
}

// sumZigzagVector adds several numbers at the same time.
//
// Parameters: refer to [sumZigzag].
func sumZigzagVector(residual []int32) uint64 {
	var sum halves
	width := simd.BroadcastInt32s(0).Len()
	for len(residual) >= width {
		v := simd.LoadInt32s(residual)
		sum.add(v.ShiftAllLeft(1).Xor(v.ShiftAllRight(31)).ToBits())
		residual = residual[width:]
	}
	total := sum.total()
	kernel.FinishVectors()
	return total + sumZigzagPlain(residual)
}

// secondDifference returns the second differences of the samples from index 2.
//
// Parameters:
//   - samples: the samples.
func secondDifference(samples []int32) simd.Int32s {
	middle := simd.LoadInt32s(samples[1:])
	return simd.LoadInt32s(samples[2:]).Sub(middle.Add(middle)).Add(simd.LoadInt32s(samples))
}

// sumDifferencesVector calculates several differences at the same time.
//
// Parameters: refer to [sumDifferences].
func sumDifferencesVector(left, right []int32) (sums [4]uint64) {
	var totals [4]halves
	right = right[:len(left)]
	width := simd.BroadcastInt32s(0).Len()
	for len(left) >= width+2 {
		l, r := secondDifference(left), secondDifference(right)
		totals[0].add(l.Abs().ToBits())
		totals[1].add(r.Abs().ToBits())
		totals[2].add(l.Add(r).ShiftAllRight(1).Abs().ToBits())
		totals[3].add(l.Sub(r).Abs().ToBits())
		left, right = left[width:], right[width:]
	}
	for i := range totals {
		sums[i] = totals[i].total()
	}
	kernel.FinishVectors()
	for i, v := range sumDifferencesPlain(left, right) {
		sums[i] += v
	}
	return sums
}
