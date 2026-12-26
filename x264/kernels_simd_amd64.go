// Vector code for the x264 encoder
// Copyright (C) 2003-2025 x264 project
//
// This file is part of ffmpeg-go.
//
// ffmpeg-go is free software; you can redistribute it and/or modify
// it under the terms of the GNU General Public License as published by
// the Free Software Foundation; either version 2 of the License, or
// (at your option) any later version.
//
// ffmpeg-go is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU General Public License for more details.

// Ported to Go from common/pixel.c and common/mc.c in x264 core 165, commit b35605ac.

//go:build goexperiment.simd

package x264

import (
	"simd/archsimd"

	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() { byteKernels.Add("avx2", vectorKernels(plainKernels[uint8]()), archsimd.X86.AVX2()) }

// The compiler must not put the functions that make kernels in a different function. Then, the kernels are slow, because the
// compiler does not inline functions in a large function.

// vectorKernels replaces functions with vector versions.
//
// Parameters:
//   - k: the plain functions.
func vectorKernels(k kernels[uint8]) kernels[uint8] {
	for size := range blockSizes {
		width, height := blockWidths[size], blockHeights[size]
		switch {
		case width == 16:
			k.sad[size], k.ssd[size], k.satd[size] = newSADAVX2(16, height), clearAfter(newSSDAVX2(16, height)), clearAfter(newSATD16AVX2(height))
		case width == 8 && height >= 4:
			k.sad[size], k.ssd[size], k.satd[size] = newSADAVX2(8, height), clearAfter(newSSDAVX2(8, height)), clearAfter(newSATD8AVX2(height))
		case width == 4 && height >= 4:
			k.sad[size], k.satd[size] = newSAD4AVX2(height), clearAfter(newSATD4AVX2(height))
		}
	}
	k.satd[size8x4], k.satd[size4x4] = clearAfter(satd8x4AVX2), clearAfter(satd4x4AVX2)
	k.sa8d[size16x16], k.sa8d[size8x8] = clearAfter(newSA8DAVX2(16)), clearAfter(newSA8DAVX2(8))
	k.mean, k.weightedMean, k.weigh, k.copy = meanBlocksAVX2, weightedMeanAVX2, weighBlockAVX2, copyBlockAVX2
	k.moveChroma, k.halfPlanes, k.shrink = moveChromaAVX2, halfPlanesAVX2, shrinkAVX2
	return k
}

// newSADAVX2 is [newSAD] with vectors for blocks with 16 or 8 columns.
//
// Parameters: refer to newSAD.
//
//go:noinline
func newSADAVX2(width, height int) compareFunc[uint8] {
	rows := 16 / width
	return func(a []uint8, strideA int, b []uint8, strideB int) int {
		pixels.PrepareSmallVectors()
		p, q := pixels.NewView(a, strideA, width, height), pixels.NewView(b, strideB, width, height)
		sum := archsimd.BroadcastUint64x2(0)
		for y := 0; y < height; y += rows {
			sum = sum.Add(p.LoadGroup(y*strideA, strideA, width).SumOf8AbsDiff(q.LoadGroup(y*strideB, strideB, width)))
		}
		return int(sum.GetElem(0) + sum.GetElem(1))
	}
}

// loadPair4 reads two rows with four samples.
//
// Parameters:
//   - v: the block.
//   - at: the position of the first row.
//   - step: the distance to the second row.
func loadPair4(v pixels.View, at, step int) archsimd.Uint8x16 {
	return v.Load4(at).AsUint32x4().InterleaveLo(v.Load4(at + step).AsUint32x4()).AsUint8x16()
}

// newSAD4AVX2 is [newSAD] with vectors for blocks with 4 columns.
//
// Parameters:
//   - height: the number of rows.
//
//go:noinline
func newSAD4AVX2(height int) compareFunc[uint8] {
	return func(a []uint8, strideA int, b []uint8, strideB int) int {
		pixels.PrepareSmallVectors()
		p, q := pixels.NewView(a, strideA, 4, height), pixels.NewView(b, strideB, 4, height)
		sum := archsimd.BroadcastUint64x2(0)
		for y := 0; y < height; y += 2 {
			sum = sum.Add(loadPair4(p, y*strideA, strideA).SumOf8AbsDiff(loadPair4(q, y*strideB, strideB)))
		}
		return int(sum.GetElem(0))
	}
}

// subtract returns the difference of two groups of samples.
//
// Parameters:
//   - a, b: the groups.
func subtract(a, b archsimd.Uint8x16) archsimd.Int16x16 {
	return a.ExtendToUint16().AsInt16x16().Sub(b.ExtendToUint16().AsInt16x16())
}

// clearAfter makes a function that prepares the processor for code without 256-bit vectors after the comparison. This is a second
// function, because in one function the compiler moves vector instructions to the end.
//
// Parameters:
//   - f: the comparison.
//
//go:noinline
func clearAfter(f compareFunc[uint8]) compareFunc[uint8] {
	return func(a []uint8, strideA int, b []uint8, strideB int) int {
		result := f(a, strideA, b, strideB)
		archsimd.ClearAVXUpperBits()
		return result
	}
}

// addLanes adds the values in a vector.
//
// Parameters:
//   - v: the values.
func addLanes(v archsimd.Int32x8) int {
	half := v.GetLo().Add(v.GetHi())
	return int(half.GetElem(0) + half.GetElem(1) + half.GetElem(2) + half.GetElem(3))
}

// newSSDAVX2 is [newSSD] with vectors for blocks with 16 or 8 columns.
//
// Parameters: refer to newSSD.
//
//go:noinline
func newSSDAVX2(width, height int) compareFunc[uint8] {
	rows := 16 / width
	return func(a []uint8, strideA int, b []uint8, strideB int) int {
		p, q := pixels.NewView(a, strideA, width, height), pixels.NewView(b, strideB, width, height)
		sum := archsimd.BroadcastInt32x8(0)
		for y := 0; y < height; y += rows {
			d := subtract(p.LoadGroup(y*strideA, strideA, width), q.LoadGroup(y*strideB, strideB, width))
			sum = sum.Add(d.DotProductPairs(d))
		}
		return addLanes(sum)
	}
}

// The transforms do the vertical steps first. The last horizontal step operates on pairs of values. The sum of |a+b| and |a-b| is
// two times the larger one of |a| and |b|, thus the code calculates only the larger one.

// finishRows4 does the horizontal steps of the 4x4 transform for two rows. The result has the sums for pairs of values. Only the
// lower half of each value of 32 bits is correct.
//
// Parameters:
//   - a, b: the rows. Each group of four values is a row of a different block.
func finishRows4(a, b archsimd.Int16x16) archsimd.Int16x16 {
	low, high := a.AsInt32x8().InterleaveLoGrouped(b.AsInt32x8()).AsInt64x4(), a.AsInt32x8().InterleaveHiGrouped(b.AsInt32x8()).AsInt64x4()
	left, right := low.InterleaveLoGrouped(high).AsInt16x16(), low.InterleaveHiGrouped(high).AsInt16x16()
	return largerOfPairs(left.Add(right)).Add(largerOfPairs(left.Sub(right)))
}

// largerOfPairs returns the larger absolute value of each pair, in the lower half of 32 bits.
//
// Parameters:
//   - v: the pairs.
func largerOfPairs(v archsimd.Int16x16) archsimd.Int16x16 {
	v = v.Abs()
	return v.Max(v.AsUint32x8().ShiftAllRight(16).AsInt16x16())
}

// lowerHalves returns the lower halves of values with 32 bits.
//
// Parameters:
//   - v: the values.
func lowerHalves(v archsimd.Int16x16) archsimd.Int32x8 {
	return v.AsUint32x8().ShiftAllLeft(16).ShiftAllRight(16).AsInt32x8()
}

// transform4x4 returns the sums of the absolute values after the transform of 4x4 blocks.
//
// Parameters:
//   - d0, d1, d2, d3: the rows. Each group of four values is a row of a different block.
func transform4x4(d0, d1, d2, d3 archsimd.Int16x16) archsimd.Int32x8 {
	s0, s1, s2, s3 := d0.Add(d1), d0.Sub(d1), d2.Add(d3), d2.Sub(d3)
	return lowerHalves(finishRows4(s0.Add(s2), s1.Add(s3)).Add(finishRows4(s0.Sub(s2), s1.Sub(s3))))
}

// newSATD16AVX2 is [newSATD] with vectors for blocks with 16 columns.
//
// Parameters:
//   - height: the number of rows.
//
//go:noinline
func newSATD16AVX2(height int) compareFunc[uint8] {
	return func(a []uint8, strideA int, b []uint8, strideB int) int {
		p, q := pixels.NewView(a, strideA, 16, height), pixels.NewView(b, strideB, 16, height)
		sum := archsimd.BroadcastInt32x8(0)
		for y := 0; y < height; y += 4 {
			i, j := y*strideA, y*strideB
			sum = sum.Add(transform4x4(
				subtract(p.Load16(i), q.Load16(j)), subtract(p.Load16(i+strideA), q.Load16(j+strideB)),
				subtract(p.Load16(i+2*strideA), q.Load16(j+2*strideB)), subtract(p.Load16(i+3*strideA), q.Load16(j+3*strideB)),
			))
		}
		return addLanes(sum)
	}
}

// newSATD8AVX2 is [newSATD] with vectors for blocks with 8 columns and a minimum of 8 rows. It puts two rows in each vector. The
// distance between these rows is 4.
//
// Parameters:
//   - height: the number of rows.
//
//go:noinline
func newSATD8AVX2(height int) compareFunc[uint8] {
	return func(a []uint8, strideA int, b []uint8, strideB int) int {
		p, q := pixels.NewView(a, strideA, 8, height), pixels.NewView(b, strideB, 8, height)
		sum := archsimd.BroadcastInt32x8(0)
		for y := 0; y < height; y += 8 {
			i, j, m, n := y*strideA, y*strideB, 4*strideA, 4*strideB
			d0 := subtract(p.LoadGroup(i, m, 8), q.LoadGroup(j, n, 8))
			d1 := subtract(p.LoadGroup(i+strideA, m, 8), q.LoadGroup(j+strideB, n, 8))
			d2 := subtract(p.LoadGroup(i+2*strideA, m, 8), q.LoadGroup(j+2*strideB, n, 8))
			d3 := subtract(p.LoadGroup(i+3*strideA, m, 8), q.LoadGroup(j+3*strideB, n, 8))
			sum = sum.Add(transform4x4(d0, d1, d2, d3))
		}
		return addLanes(sum)
	}
}

// newSATD4AVX2 is [newSATD] with vectors for blocks with 4 columns and a minimum of 8 rows. It puts two rows in each vector. The
// distance between these rows is 4.
//
// Parameters:
//   - height: the number of rows.
//
//go:noinline
func newSATD4AVX2(height int) compareFunc[uint8] {
	return func(a []uint8, strideA int, b []uint8, strideB int) int {
		p, q := pixels.NewView(a, strideA, 4, height), pixels.NewView(b, strideB, 4, height)
		sum := archsimd.BroadcastInt32x8(0)
		for y := 0; y < height; y += 8 {
			i, j, m, n := y*strideA, y*strideB, 4*strideA, 4*strideB
			d0 := subtract(loadPair4(p, i, m), loadPair4(q, j, n))
			d1 := subtract(loadPair4(p, i+strideA, m), loadPair4(q, j+strideB, n))
			d2 := subtract(loadPair4(p, i+2*strideA, m), loadPair4(q, j+2*strideB, n))
			d3 := subtract(loadPair4(p, i+3*strideA, m), loadPair4(q, j+3*strideB, n))
			sum = sum.Add(transform4x4(d0, d1, d2, d3))
		}
		return addLanes(sum)
	}
}

// satd8x4AVX2 is [satd8x4] with vectors.
//
// Parameters: refer to [compareFunc].
func satd8x4AVX2(a []uint8, strideA int, b []uint8, strideB int) int {
	p, q := pixels.NewView(a, strideA, 8, 4), pixels.NewView(b, strideB, 8, 4)
	return addLanes(transform4x4(
		subtract(p.Load8(0), q.Load8(0)), subtract(p.Load8(strideA), q.Load8(strideB)),
		subtract(p.Load8(2*strideA), q.Load8(2*strideB)), subtract(p.Load8(3*strideA), q.Load8(3*strideB)),
	))
}

// satd4x4AVX2 is [satd4x4] with vectors.
//
// Parameters: refer to [compareFunc].
func satd4x4AVX2(a []uint8, strideA int, b []uint8, strideB int) int {
	p, q := pixels.NewView(a, strideA, 4, 4), pixels.NewView(b, strideB, 4, 4)
	return addLanes(transform4x4(
		subtract(p.Load4(0), q.Load4(0)), subtract(p.Load4(strideA), q.Load4(strideB)),
		subtract(p.Load4(2*strideA), q.Load4(2*strideB)), subtract(p.Load4(3*strideA), q.Load4(3*strideB)),
	))
}

// finishRows8 does the horizontal steps of the 8x8 transform for two rows. Refer to [finishRows4].
//
// Parameters:
//   - a, b: the rows. Each half of a vector is a row of a different block.
func finishRows8(a, b archsimd.Int16x16) archsimd.Int16x16 {
	left := a.AsInt64x4().InterleaveLoGrouped(b.AsInt64x4()).AsInt16x16()
	right := a.AsInt64x4().InterleaveHiGrouped(b.AsInt64x4()).AsInt16x16()
	return finishRows4(left.Add(right), left.Sub(right))
}

// subtractRows8 returns the differences of two rows with a distance of 4, after the first step of the 8x8 transform.
//
// Parameters:
//   - p, q: the blocks.
//   - i, j: the positions of the first row.
//   - m, n: the distances to the second row.
//   - size: the number of columns.
func subtractRows8(p, q pixels.View, i, j, m, n, size int) (sum, difference archsimd.Int16x16) {
	a, b := subtract(p.LoadPart(i, size), q.LoadPart(j, size)), subtract(p.LoadPart(i+m, size), q.LoadPart(j+n, size))
	return a.Add(b), a.Sub(b)
}

// finishHalf8 does the remaining steps of the 8x8 transform for four rows after the first step.
//
// Parameters:
//   - d0, d1, d2, d3: the rows.
func finishHalf8(d0, d1, d2, d3 archsimd.Int16x16) archsimd.Int32x8 {
	s0, s1, s2, s3 := d0.Add(d2), d1.Add(d3), d0.Sub(d2), d1.Sub(d3)
	return lowerHalves(finishRows8(s0.Add(s1), s0.Sub(s1)).Add(finishRows8(s2.Add(s3), s2.Sub(s3))))
}

// newSA8DAVX2 is [newSA8D] with vectors.
//
// Parameters: refer to newSA8D.
//
//go:noinline
func newSA8DAVX2(size int) compareFunc[uint8] {
	return func(a []uint8, strideA int, b []uint8, strideB int) int {
		p, q := pixels.NewView(a, strideA, size, size), pixels.NewView(b, strideB, size, size)
		sum := archsimd.BroadcastInt32x8(0)
		for y := 0; y < size; y += 8 {
			i, j := y*strideA, y*strideB
			s0, d0 := subtractRows8(p, q, i, j, 4*strideA, 4*strideB, size)
			s1, d1 := subtractRows8(p, q, i+strideA, j+strideB, 4*strideA, 4*strideB, size)
			s2, d2 := subtractRows8(p, q, i+2*strideA, j+2*strideB, 4*strideA, 4*strideB, size)
			s3, d3 := subtractRows8(p, q, i+3*strideA, j+3*strideB, 4*strideA, 4*strideB, size)
			sum = sum.Add(finishHalf8(s0, s1, s2, s3)).Add(finishHalf8(d0, d1, d2, d3))
		}
		return (addLanes(sum) + 1) >> 1
	}
}

// partWidth returns the number of columns in the next step of a row.
//
// Parameters:
//   - left: the number of columns that remain.
func partWidth(left int) int {
	switch {
	case left >= 16:
		return 16
	case left >= 8:
		return 8
	case left >= 4:
		return 4
	}
	return 2
}

// meanBlocksAVX2 is [meanBlocks] with vectors.
//
// Parameters: refer to meanBlocks.
func meanBlocksAVX2(dst []uint8, strideD int, a []uint8, strideA int, b []uint8, strideB, width, height int) {
	pixels.PrepareSmallVectors()
	d, p, q := pixels.NewView(dst, strideD, width, height), pixels.NewView(a, strideA, width, height), pixels.NewView(b, strideB, width, height)
	for x := 0; x < width; {
		part := partWidth(width - x)
		if part == 16 {
			for y := range height {
				d.Store16(y*strideD+x, p.Load16(y*strideA+x).Average(q.Load16(y*strideB+x)))
			}
		} else {
			for y := range height {
				d.StorePart(y*strideD+x, part, p.LoadPart(y*strideA+x, part).Average(q.LoadPart(y*strideB+x, part)))
			}
		}
		x += part
	}
}

// weightedMeanAVX2 is [weightedMean] with vectors.
//
// Parameters: refer to weightedMean.
func weightedMeanAVX2(dst []uint8, strideD int, a []uint8, strideA int, b []uint8, strideB, width, height, weightA int) {
	d, p, q := pixels.NewView(dst, strideD, width, height), pixels.NewView(a, strideA, width, height), pixels.NewView(b, strideB, width, height)
	factorA, factorB := archsimd.BroadcastInt16x16(int16(weightA)), archsimd.BroadcastInt16x16(int16(64-weightA))
	round := archsimd.BroadcastInt16x16(32)
	for x := 0; x < width; {
		part := partWidth(width - x)
		for y := range height {
			u := p.LoadPart(y*strideA+x, part).ExtendToUint16().AsInt16x16().Mul(factorA)
			v := q.LoadPart(y*strideB+x, part).ExtendToUint16().AsInt16x16().Mul(factorB)
			d.StorePart(y*strideD+x, part, pixels.LimitToBytes(u.Add(v).Add(round).ShiftAllRight(6)))
		}
		x += part
	}
	archsimd.ClearAVXUpperBits()
}

// weighBlockAVX2 is [weighBlock] with vectors.
//
// Parameters: refer to weighBlock.
func weighBlockAVX2(dst []uint8, strideD int, src []uint8, strideS int, w *weight, width, height int) {
	d, s := pixels.NewView(dst, strideD, width, height), pixels.NewView(src, strideS, width, height)
	// A multiplication replaces the shift, because a shift by a variable needs a slow instruction. It cannot replace a shift by zero.
	factor, shift := w.scale, w.denom
	if shift == 0 {
		factor, shift = 2*factor, 1
	}
	scale, offset := archsimd.BroadcastUint16x16(uint16(factor)), archsimd.BroadcastInt16x16(int16(w.offset))
	round, divisor := archsimd.BroadcastUint16x16(uint16(1<<w.denom>>1)), archsimd.BroadcastUint16x16(1<<(16-shift))
	for x := 0; x < width; {
		part := partWidth(width - x)
		for y := range height {
			v := s.LoadPart(y*strideS+x, part).ExtendToUint16().Mul(scale).Add(round).MulHigh(divisor).AsInt16x16().Add(offset)
			d.StorePart(y*strideD+x, part, pixels.LimitToBytes(v))
		}
		x += part
	}
	archsimd.ClearAVXUpperBits()
}

// copyBlockAVX2 is [copyBlock] with vectors.
//
// Parameters: refer to copyBlock.
func copyBlockAVX2(dst []uint8, strideD int, src []uint8, strideS, width, height int) {
	pixels.PrepareSmallVectors()
	d, s := pixels.NewView(dst, strideD, width, height), pixels.NewView(src, strideS, width, height)
	for x := 0; x < width; {
		part := partWidth(width - x)
		for y := range height {
			d.StorePart(y*strideD+x, part, s.LoadPart(y*strideS+x, part))
		}
		x += part
	}
}

var (
	// neighborPairs puts each chroma sample beside the next sample of the same plane. The second half starts at the third sample,
	// thus the code does not read more samples than the plain code.
	neighborPairs = [32]int8{
		0, 2, 1, 3, 2, 4, 3, 5, 4, 6, 5, 7, 6, 8, 7, 9,
		6, 8, 7, 9, 8, 10, 9, 11, 10, 12, 11, 13, 12, 14, 13, 15,
	}
	// neighborPairs4 is the same for blocks with 4 columns. The second half of the vector starts at the third sample.
	neighborPairs4 = [16]int8{0, 2, 1, 3, 2, 4, 3, 5, 4, 6, 5, 7, 6, 14, 7, 15}
	// splitPlanes puts the samples of the blue plane before those of the red plane.
	splitPlanes = [16]int8{0, 2, 4, 6, 8, 10, 12, 14, 1, 3, 5, 7, 9, 11, 13, 15}
	// splitPlanes4 is the same for samples with 16 bits.
	splitPlanes4 = [16]int8{0, 4, 8, 12, 2, 6, 10, 14, 0, 4, 8, 12, 2, 6, 10, 14}
)

// moveChromaAVX2 is [moveChroma] with vectors.
//
// Parameters: refer to moveChroma.
func moveChromaAVX2(blue, red []uint8, strideD int, src []uint8, at, strideS, x, y, width, height int) {
	at += y>>3*strideS + x>>3*2
	fx, fy := x&7, y&7
	// Each value of 16 bits has the factors for two samples beside each other.
	above, below := uint16((8-fx)*(8-fy)|fx*(8-fy)<<8), uint16((8-fx)*fy|fx*fy<<8)
	switch width {
	case 8:
		moveChroma8AVX2(blue, red, strideD, src[at:], strideS, height, above, below)
	case 4:
		moveChroma4AVX2(blue, red, strideD, src[at:], strideS, height, above, below)
	default:
		moveChroma(blue, red, strideD, src, at, strideS, fx, fy, width, height)
	}
}

// moveChroma8AVX2 writes the prediction of two chroma blocks with 8 columns.
//
// Parameters:
//   - blue, red, strideD: gets the predictions, and the distance between their rows.
//   - src, strideS: the pairs of samples of the reference picture, and the distance between two rows.
//   - height: the number of rows.
//   - above, below: the factors for a row and for the next row.
func moveChroma8AVX2(blue, red []uint8, strideD int, src []uint8, strideS, height int, above, below uint16) {
	s := pixels.NewView(src, strideS, 18, height+1)
	u, v := pixels.NewView(blue, strideD, 8, height), pixels.NewView(red, strideD, 8, height)
	order, split := archsimd.LoadInt8x32Array(&neighborPairs), archsimd.LoadInt8x16Array(&splitPlanes)
	factors, factorsBelow := archsimd.BroadcastUint16x16(above).AsInt8x32(), archsimd.BroadcastUint16x16(below).AsInt8x32()
	round := archsimd.BroadcastInt16x16(32)
	row := archsimd.BroadcastUint8x32(0).SetLo(s.Load16(0)).SetHi(s.Load16(2)).PermuteOrZeroGrouped(order)
	for i := range height {
		next := (i + 1) * strideS
		following := archsimd.BroadcastUint8x32(0).SetLo(s.Load16(next)).SetHi(s.Load16(next + 2)).PermuteOrZeroGrouped(order)
		sum := row.DotProductPairsSaturated(factors).Add(following.DotProductPairsSaturated(factorsBelow))
		planes := pixels.LimitToBytes(sum.Add(round).ShiftAllRight(6)).PermuteOrZero(split).AsUint64x2()
		u.Store8(i*strideD, planes.AsUint8x16())
		v.Store8(i*strideD, planes.InterleaveHi(planes).AsUint8x16())
		row = following
	}
	archsimd.ClearAVXUpperBits()
}

// moveChroma4AVX2 is [moveChroma8AVX2] for blocks with 4 columns.
//
// Parameters: refer to moveChroma8AVX2.
func moveChroma4AVX2(blue, red []uint8, strideD int, src []uint8, strideS, height int, above, below uint16) {
	pixels.PrepareSmallVectors()
	s := pixels.NewView(src, strideS, 10, height+1)
	u, v := pixels.NewView(blue, strideD, 4, height), pixels.NewView(red, strideD, 4, height)
	order, split := archsimd.LoadInt8x16Array(&neighborPairs4), archsimd.LoadInt8x16Array(&splitPlanes4)
	factors, factorsBelow := archsimd.BroadcastUint16x8(above).AsInt8x16(), archsimd.BroadcastUint16x8(below).AsInt8x16()
	round := archsimd.BroadcastInt16x8(32)
	row := s.LoadPair8(0, 2).PermuteOrZero(order)
	for i := range height {
		next := (i + 1) * strideS
		following := s.LoadPair8(next, next+2).PermuteOrZero(order)
		sum := row.DotProductPairsSaturated(factors).Add(following.DotProductPairsSaturated(factorsBelow)).Add(round).ShiftAllRight(6)
		planes := sum.AsUint8x16().PermuteOrZero(split).AsUint64x2()
		u.Store4(i*strideD, planes.AsUint8x16())
		v.Put4(i*strideD, planes.AsUint32x4().GetElem(1))
		row = following
	}
}

// tap6Words is [tap6] with vectors of 16-bit values.
//
// Parameters: refer to tap6.
func tap6Words(a, b, c, d, e, f archsimd.Uint8x16) archsimd.Int16x16 {
	add := func(p, q archsimd.Uint8x16) archsimd.Int16x16 {
		return p.ExtendToUint16().AsInt16x16().Add(q.ExtendToUint16().AsInt16x16())
	}
	// The factors are 1, -5 and 20. The function calculates (4*(c+d) - (b+e)) * 5 + a + f.
	inner := add(c, d).ShiftAllLeft(2).Sub(add(b, e))
	return inner.ShiftAllLeft(2).Add(inner).Add(add(a, f))
}

// tap6Wide is [tap6] with vectors of 32-bit values.
//
// Parameters:
//   - b: the values. The function uses 13 of them.
func tap6Wide(b []int32) archsimd.Int32x8 {
	load := func(i int) archsimd.Int32x8 { return archsimd.LoadInt32x8Array((*[8]int32)(b[i:])) }
	inner := load(2).Add(load(3)).ShiftAllLeft(2).Sub(load(1).Add(load(4)))
	return inner.ShiftAllLeft(2).Add(inner).Add(load(0).Add(load(5)))
}

// halfPlanesAVX2 is [halfPlanes] with vectors.
//
// Parameters: refer to halfPlanes.
func halfPlanesAVX2(p *planes[uint8], at, stride, width, height int, buffer []int32) {
	if width < 32 {
		halfPlanes(p, at, stride, width, height, buffer)
		return
	}
	buffer = buffer[:width+5]
	src := pixels.NewView(p[0][at-2*stride-2:], stride, width+5, height+5)
	beside, between, center := pixels.NewView(p[1][at:], stride, width, height), pixels.NewView(p[2][at-2:], stride, width+5, height),
		pixels.NewView(p[3][at:], stride, width, height)
	half, halfWide := archsimd.BroadcastInt16x16(16), archsimd.BroadcastInt32x8(512)
	for y := range height {
		row := y * stride
		for x := 0; x < width+5; x += 16 {
			x := min(x, width+5-16) // The last group overlaps the group before it.
			i := row + x
			v := tap6Words(src.Load16(i), src.Load16(i+stride), src.Load16(i+2*stride), src.Load16(i+3*stride), src.Load16(i+4*stride), src.Load16(i+5*stride))
			between.Store16(i, pixels.LimitToBytes(v.Add(half).ShiftAllRight(5)))
			v.GetLo().ExtendToInt32().Store(buffer[x:])
			v.GetHi().ExtendToInt32().Store(buffer[x+8:])
		}
		middle := row + 2*stride
		for x := 0; x < width; x += 16 {
			x := min(x, width-16)
			i := middle + x
			v := tap6Words(src.Load16(i), src.Load16(i+1), src.Load16(i+2), src.Load16(i+3), src.Load16(i+4), src.Load16(i+5))
			beside.Store16(row+x, pixels.LimitToBytes(v.Add(half).ShiftAllRight(5)))
			low, high := tap6Wide(buffer[x:]).Add(halfWide).ShiftAllRight(10), tap6Wide(buffer[x+8:]).Add(halfWide).ShiftAllRight(10)
			words := low.ConcatPermute128Scalars(0, 2, high).SaturateToInt16ConcatGrouped(low.ConcatPermute128Scalars(1, 3, high))
			center.Store16(row+x, pixels.LimitToBytes(words))
		}
	}
	archsimd.ClearAVXUpperBits()
}

// shrinkAVX2 is [shrink] with vectors.
//
// Parameters: refer to shrink.
func shrinkAVX2(dst *planes[uint8], at, strideD int, src []uint8, strideS, width, height int) {
	if width < 16 {
		shrink(dst, at, strideD, src, strideS, width, height)
		return
	}
	s := pixels.NewView(src, strideS, 2*width+1, 2*height+1)
	var out [4]pixels.View
	for i := range out {
		out[i] = pixels.NewView(dst[i][at:], strideD, width, height)
	}
	low := archsimd.BroadcastUint16x16(0xFF)
	// mean returns the averages of the samples in two columns.
	mean := func(a, b archsimd.Uint16x16) archsimd.Uint8x16 { return pixels.ToBytes(a.Average(b)) }
	for y := range height {
		for x := 0; x < width; x += 16 {
			x := min(x, width-16)
			i, j := 2*y*strideS+2*x, y*strideD+x
			above, middle, below := s.Load32(i), s.Load32(i+strideS), s.Load32(i+2*strideS)
			first, second := above.Average(middle).AsUint16x16(), middle.Average(below).AsUint16x16()
			out[0].Store16(j, mean(first.And(low), first.ShiftAllRight(8)))
			out[2].Store16(j, mean(second.And(low), second.ShiftAllRight(8)))
			above, middle, below = s.Load32(i+1), s.Load32(i+1+strideS), s.Load32(i+1+2*strideS)
			first, second = above.Average(middle).AsUint16x16(), middle.Average(below).AsUint16x16()
			out[1].Store16(j, mean(first.And(low), first.ShiftAllRight(8)))
			out[3].Store16(j, mean(second.And(low), second.ShiftAllRight(8)))
		}
	}
	archsimd.ClearAVXUpperBits()
}
