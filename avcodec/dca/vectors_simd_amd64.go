//go:build goexperiment.simd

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

package dca

import (
	"math"
	"simd/archsimd"
)

func init() {
	supported := archsimd.X86.AVX2()
	accumulate.Add("avx2", accumulateAVX2, supported)
	accumulateFixed.Add("avx2", accumulateFixedAVX2, supported)
	foldWindow.Add("avx2", foldWindowAVX2, supported)
	sumProducts.Add("avx2", sumProductsAVX2, supported)
	addLevels.Add("avx2", addLevelsAVX2, supported)
	nearestPredictor.Add("avx2", nearestPredictorAVX2, supported)
}

// reversed is the order of the elements that turns a vector around.
var reversed = [8]uint32{7, 6, 5, 4, 3, 2, 1, 0}

// accumulateAVX2 is the AVX2 version of accumulate. All lengths are multiples of 16.
//
// Parameters: refer to accumulate.
func accumulateAVX2(sums, window, block []float32) {
	n := len(block) / 2
	reverse := archsimd.LoadUint32x8Array(&reversed)
	for i := 0; i+8 <= n; i += 8 {
		a, b := archsimd.LoadFloat32x8(sums[i:]), archsimd.LoadFloat32x8(sums[n+i:])
		c, d := archsimd.LoadFloat32x8(sums[2*n+i:]), archsimd.LoadFloat32x8(sums[3*n+i:])
		first := archsimd.LoadFloat32x8(block[n-8-i:]).Permute(reverse)
		second := archsimd.LoadFloat32x8(block[2*n-8-i:]).Permute(reverse)
		a.Sub(archsimd.LoadFloat32x8(window[i:]).Mul(first)).Store(sums[i:])
		b.Add(archsimd.LoadFloat32x8(window[n+i:]).Mul(archsimd.LoadFloat32x8(block[i:]))).Store(sums[n+i:])
		c.Add(archsimd.LoadFloat32x8(window[2*n+i:]).Mul(archsimd.LoadFloat32x8(block[n+i:]))).Store(sums[2*n+i:])
		d.Add(archsimd.LoadFloat32x8(window[3*n+i:]).Mul(second)).Store(sums[3*n+i:])
	}
	archsimd.ClearAVXUpperBits()
}

// extend loads 4 numbers for a multiplication with a result of 64 bits.
//
// Parameters:
//   - s: the numbers.
func extend(s []int32) archsimd.Int32x8 { return archsimd.LoadInt32x4(s).ExtendToInt64().AsInt32x8() }

// accumulateFixedAVX2 is the AVX2 version of accumulateFixed. All lengths are multiples of 16.
//
// Parameters: refer to accumulateFixed.
func accumulateFixedAVX2(sums []int64, window, block []int32) {
	n := len(block) / 2
	for i := 0; i+4 <= n; i += 4 {
		first := archsimd.LoadInt32x4(block[n-4-i:]).PermuteScalars(3, 2, 1, 0).ExtendToInt64().AsInt32x8()
		second := archsimd.LoadInt32x4(block[2*n-4-i:]).PermuteScalars(3, 2, 1, 0).ExtendToInt64().AsInt32x8()
		archsimd.LoadInt64x4(sums[i:]).Add(extend(window[i:]).MulWidenEven(extend(block[i:]))).Store(sums[i:])
		archsimd.LoadInt64x4(sums[n+i:]).Add(extend(window[n+i:]).MulWidenEven(first)).Store(sums[n+i:])
		archsimd.LoadInt64x4(sums[2*n+i:]).Add(extend(window[2*n+i:]).MulWidenEven(extend(block[n+i:]))).Store(sums[2*n+i:])
		archsimd.LoadInt64x4(sums[3*n+i:]).Add(extend(window[3*n+i:]).MulWidenEven(second)).Store(sums[3*n+i:])
	}
	archsimd.ClearAVXUpperBits()
}

// oddElements is not zero for the elements with an odd index.
var oddElements = [8]int32{0, -1, 0, -1, 0, -1, 0, -1}

// multiplyVector returns the high half of the products, with a rounded result.
//
// Parameters:
//   - a, b: the factors.
//   - odd: the elements with an odd index.
//   - half: 1<<31 in each element.
func multiplyVector(a, b archsimd.Int32x8, odd archsimd.Mask32x8, half archsimd.Int64x4) archsimd.Int32x8 {
	even := a.MulWidenEven(b).Add(half).AsUint64x4().ShiftAllRight(32).AsInt32x8()
	high := a.PermuteScalarsGrouped(1, 1, 3, 3).MulWidenEven(b.PermuteScalarsGrouped(1, 1, 3, 3)).Add(half).AsInt32x8()
	return high.IfElse(odd, even)
}

// oddMask returns the mask for multiplyVector.
func oddMask() archsimd.Mask32x8 { return archsimd.LoadInt32x8Array(&oddElements).ToMask() }

// foldWindowAVX2 is the AVX2 version of foldWindow.
//
// Parameters: refer to foldWindowPlain.
func foldWindowAVX2(dst *[64]int32, samples, window *[512]int32) {
	odd, half := oddMask(), archsimd.BroadcastInt64x4(1<<31)
	for i := 0; i < len(dst); i += 8 {
		sum := archsimd.LoadInt32x8(dst[i:])
		for j := i; j < len(samples); j += len(dst) {
			sum = sum.Add(multiplyVector(archsimd.LoadInt32x8(samples[j:]), archsimd.LoadInt32x8(window[j:]), odd, half))
		}
		sum.Store(dst[i:])
	}
	archsimd.ClearAVXUpperBits()
}

// sumProductsAVX2 is the AVX2 version of sumProducts.
//
// Parameters: refer to sumProductsPlain.
func sumProductsAVX2(a, b *[coreSubbands]int32) int32 {
	odd, half := oddMask(), archsimd.BroadcastInt64x4(1<<31)
	var sum archsimd.Int32x8
	for i := 0; i < len(a); i += 8 {
		sum = sum.Add(multiplyVector(archsimd.LoadInt32x8(a[i:]), archsimd.LoadInt32x8(b[i:]), odd, half).ShiftAllRight(3))
	}
	var parts [8]int32
	sum.StoreArray(&parts)
	archsimd.ClearAVXUpperBits()
	return parts[0] + parts[1] + parts[2] + parts[3] + parts[4] + parts[5] + parts[6] + parts[7]
}

// addLevelsAVX2 is the AVX2 version of addLevels. It uses 32 levels at the same time.
//
// Parameters: refer to addLevelsPlain.
func addLevelsAVX2(dst, src []int16, gain int16, additions *levelSums) {
	src = src[:len(dst)]
	gains, limit, low := archsimd.BroadcastInt16x16(gain), archsimd.BroadcastInt16x16(255), archsimd.BroadcastInt16x16(255)
	groupSize, outside := archsimd.BroadcastUint8x32(16), archsimd.BroadcastUint8x32(0x70)
	// compare returns the larger levels and the limited differences.
	compare := func(i int) (larger, difference archsimd.Int16x16) {
		a, b := archsimd.LoadInt16x16(dst[i:]), archsimd.LoadInt16x16(src[i:]).Add(gains)
		larger = a.Max(b)
		return larger, larger.Sub(a.Min(b)).Min(limit)
	}
	i := 0
	for ; i+32 <= len(dst); i += 32 {
		larger0, difference0 := compare(i)
		larger1, difference1 := compare(i + 16)
		// Each difference has 8 bits. Put the second vector into the high bytes of the first one.
		index := difference0.Or(difference1.ShiftAllLeft(8)).AsUint8x32()
		var sum archsimd.Uint8x32
		for g := range additions.groups {
			// If the index is not in the group, its highest bit is set, and the result is zero.
			part := archsimd.LoadUint8x32Array(&additions.groups[g]).PermuteOrZeroGrouped(index.AddSaturated(outside).AsInt8x32())
			sum, index = sum.Or(part), index.Sub(groupSize)
		}
		larger0.Add(sum.AsInt16x16().And(low)).Store(dst[i:])
		larger1.Add(sum.AsUint16x16().ShiftAllRight(8).AsInt16x16()).Store(dst[i+16:])
	}
	archsimd.ClearAVXUpperBits()
	addLevelsPlain(dst[i:], src[i:], gain, additions)
}

// nearestPredictorAVX2 is the AVX2 version of nearestPredictor. It uses 4 predictors at the same time.
//
// Parameters: refer to nearestPredictorPlain.
func nearestPredictorAVX2(c *correlations, t *predictorTable) int {
	// A shift does not keep the sign, thus add a large number before it and remove the number after it.
	const bias = 1 << 62
	linearHalf, linearBias := archsimd.BroadcastInt64x4(bias+1<<12), archsimd.BroadcastInt64x4(bias>>13)
	squareHalf, squareBias := archsimd.BroadcastInt64x4(bias+1<<25), archsimd.BroadcastInt64x4(bias>>26)
	energy := archsimd.BroadcastInt64x4(c.energy)
	smallest := archsimd.BroadcastInt64x4(math.MaxInt64)
	var zero, best archsimd.Int64x4
	index, step := archsimd.LoadInt64x4Array(&[4]int64{0, 1, 2, 3}), archsimd.BroadcastInt64x4(4)
	for i := 0; i < len(predictors); i += 4 {
		linear, square := linearHalf, squareHalf
		for j := range c.single {
			linear = linear.Add(extend(t.coefficients[j][i:]).MulWidenEven(archsimd.BroadcastInt32x8(c.single[j])))
		}
		for j := range c.pairs {
			square = square.Add(extend(t.products[j][i:]).MulWidenEven(archsimd.BroadcastInt32x8(c.pairs[j])))
		}
		linear = linear.AsUint64x4().ShiftAllRight(13).AsInt64x4().Sub(linearBias)
		square = square.AsUint64x4().ShiftAllRight(26).AsInt64x4().Sub(squareBias)
		v := energy.Sub(linear).Sub(linear).Add(square)
		v = zero.Sub(v).IfElse(zero.Greater(v), v)
		smaller := smallest.Greater(v)
		smallest, best = v.IfElse(smaller, smallest), index.IfElse(smaller, best)
		index = index.Add(step)
	}
	var values, indexes [4]int64
	smallest.StoreArray(&values)
	best.StoreArray(&indexes)
	archsimd.ClearAVXUpperBits()
	first := 0
	for i, v := range values {
		if v < values[first] || v == values[first] && indexes[i] < indexes[first] {
			first = i
		}
	}
	return int(indexes[first])
}
