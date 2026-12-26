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

package lame

import (
	"math"
	"simd/archsimd"
)

func init() {
	supported := archsimd.X86.AVX2()
	largestOf.Add("avx2", largestOfAVX2, supported)
	largestMagnitude.Add("avx2", largestMagnitudeAVX2, supported)
	quantizeRoots.Add("avx2", quantizeRootsAVX2, supported)
	quantizeSmallRoots.Add("avx2", quantizeSmallRootsAVX2, supported)
	clearSmall.Add("avx2", clearSmallAVX2, supported)
	calculatePowers.Add("avx2", calculatePowersAVX2, supported)
	amplifyRoots.Add("avx2", amplifyRootsAVX2, supported)
	quantizationNoise.Add("avx2", quantizationNoiseAVX2, supported)
	highpass.Add("avx2", highpassAVX2, supported)
}

const lanes = 8 // The number of values in a vector.

// Some processors need approximately 70 cycles for a change between 256-bit instructions and the older instructions that Go uses
// for a usual float32. Thus the functions in this file do not use a float32 before the call of ClearAVXUpperBits: they get values
// from tables and from vectors as integers.

// These tables contain the bits of roundings and powers43.
var roundingBits, powerBits = bitsOf(roundings[:]), bitsOf(powers43[:])

// bitsOf returns the bits of the numbers in a table.
//
// Parameters:
//   - table: the table.
func bitsOf(table []float32) *[largestValue + 2]int32 {
	t := new([largestValue + 2]int32)
	for i := range t {
		t[i] = int32(math.Float32bits(table[min(i, len(table)-1)]))
	}
	return t
}

// lookUp gets eight values from a table.
//
// Parameters:
//   - values: the function writes the values here.
//   - table: the table.
//   - indexes: the positions in the table.
func lookUp(values *[lanes]int32, table *[largestValue + 2]int32, indexes *[lanes]int32) {
	for i, v := range indexes {
		values[i] = table[v]
	}
}

// largestLane returns the bits of the largest number in a vector.
//
// Parameters:
//   - v: the vector.
func largestLane(v archsimd.Float32x8) uint32 {
	half := v.GetLo().Max(v.GetHi())
	half = half.Max(half.ConcatPermuteScalars(2, 3, 2, 3, half))
	return half.Max(half.ConcatPermuteScalars(1, 1, 1, 1, half)).AsUint32x4().GetElem(0)
}

// largestOfAVX2 is the AVX2 version of [largestOf].
//
// Parameters: refer to largestOf.
func largestOfAVX2(values []int32) int32 {
	if len(values) < lanes {
		return largestOfPlain(values)
	}
	last := len(values) - lanes
	largest := archsimd.LoadInt32x8(values[last:])
	for i := 0; i < last; i += lanes {
		largest = largest.Max(archsimd.LoadInt32x8(values[i:]))
	}
	half := largest.GetLo().Max(largest.GetHi())
	half = half.Max(half.PermuteScalars(2, 3, 2, 3))
	result := max(half.GetElem(0), half.GetElem(1))
	archsimd.ClearAVXUpperBits()
	return result
}

// largestMagnitudeAVX2 is the AVX2 version of [largestMagnitude].
//
// Parameters: refer to largestMagnitude.
func largestMagnitudeAVX2(values []float32) float32 {
	if len(values) < lanes {
		return largestMagnitudePlain(values)
	}
	last := len(values) - lanes
	largest := archsimd.LoadFloat32x8(values[last:]).Abs()
	for i := 0; i < last; i += lanes {
		largest = largest.Max(archsimd.LoadFloat32x8(values[i:]).Abs())
	}
	result := largestLane(largest)
	archsimd.ClearAVXUpperBits()
	return math.Float32frombits(result)
}

// quantizeRootsAVX2 is the AVX2 version of [quantizeRoots].
//
// Parameters: refer to quantizeRoots.
func quantizeRootsAVX2(values []int32, roots []float32, factor float32) {
	var steps [lanes]int32
	last := len(values) &^ (lanes - 1)
	quantizeRootVectors(values[:last], roots, factor, &steps)
	quantizeRootsPlain(values[last:], roots[last:], factor)
}

// quantizeRootVectors quantizes roots in groups of eight.
//
// Parameters:
//   - values, roots, factor: refer to quantizeRoots.
//   - steps: a buffer. The caller has it, because an instruction that sets it to zero between those for vectors is slow.
func quantizeRootVectors(values []int32, roots []float32, factor float32, steps *[lanes]int32) {
	scale, whole := archsimd.BroadcastFloat32x8(factor), archsimd.BroadcastFloat64x4(firstWhole)
	start := archsimd.BroadcastFloat32x8(firstWhole).AsInt32x8()
	small, smallest := archsimd.LoadFloat32x8(roundings[:]), archsimd.BroadcastInt32x8(lanes-1)
	for i := 0; i < len(values); i += lanes {
		x := archsimd.LoadFloat32x8(roots[i:]).Mul(scale)
		first := x.Round().ConvertToInt32()
		rounding := small.Permute(first.AsUint32x8())
		if first.Greater(smallest).ToBits() != 0 {
			// The number of a step is too large for the short table.
			first.StoreArray(steps)
			lookUp(steps, roundingBits, steps)
			rounding = archsimd.LoadInt32x8Array(steps).AsFloat32x8()
		}
		low := x.GetLo().ConvertToFloat64().Add(whole).Add(rounding.GetLo().ConvertToFloat64())
		high := x.GetHi().ConvertToFloat64().Add(whole).Add(rounding.GetHi().ConvertToFloat64())
		archsimd.Float32x8{}.SetLo(low.ConvertToFloat32()).SetHi(high.ConvertToFloat32()).AsInt32x8().Sub(start).Store(values[i:])
	}
	archsimd.ClearAVXUpperBits()
}

// quantizeSmallRootsAVX2 is the AVX2 version of [quantizeSmallRoots].
//
// Parameters: refer to quantizeRoots.
func quantizeSmallRootsAVX2(values []int32, roots []float32, factor float32) {
	least, one := archsimd.BroadcastFloat32x8(smallRootLimit/factor), archsimd.BroadcastInt32x8(1)
	i := 0
	for ; i+lanes <= len(values); i += lanes {
		one.Masked(archsimd.LoadFloat32x8(roots[i:]).GreaterEqual(least)).Store(values[i:])
	}
	archsimd.ClearAVXUpperBits()
	quantizeSmallRootsPlain(values[i:], roots[i:], factor)
}

// clearSmallAVX2 is the AVX2 version of [clearSmall].
//
// Parameters: refer to clearSmall.
func clearSmallAVX2(values []int32, roots []float32, least float32) {
	limit := archsimd.BroadcastFloat32x8(least)
	i := 0
	for ; i+lanes <= len(values); i += lanes {
		large := archsimd.LoadFloat32x8(roots[i:]).GreaterEqual(limit)
		archsimd.LoadInt32x8(values[i:]).Masked(large).Store(values[i:])
	}
	archsimd.ClearAVXUpperBits()
	clearSmallPlain(values[i:], roots[i:], least)
}

// calculatePowersAVX2 is the AVX2 version of [calculatePowers].
//
// Parameters: refer to calculatePowers.
func calculatePowersAVX2(powers, values []float32) float32 {
	largest := archsimd.Float32x8{}
	i := 0
	for ; i+lanes <= len(powers); i += lanes {
		x := archsimd.LoadFloat32x8(values[i:]).Abs()
		low, high := x.GetLo().ConvertToFloat64(), x.GetHi().ConvertToFloat64()
		low, high = low.Mul(low.Sqrt()).Sqrt(), high.Mul(high.Sqrt()).Sqrt()
		power := archsimd.Float32x8{}.SetLo(low.ConvertToFloat32()).SetHi(high.ConvertToFloat32())
		power.Store(powers[i:])
		largest = largest.Max(power)
	}
	result := largestLane(largest)
	archsimd.ClearAVXUpperBits()
	return max(math.Float32frombits(result), calculatePowersPlain(powers[i:], values[i:]))
}

// amplifyRootsAVX2 is the AVX2 version of [amplifyRoots].
//
// Parameters: refer to amplifyRoots.
func amplifyRootsAVX2(roots []float32, factor float32) float32 {
	largest, scale := archsimd.Float32x8{}, archsimd.BroadcastFloat32x8(factor)
	i := 0
	for ; i+lanes <= len(roots); i += lanes {
		x := archsimd.LoadFloat32x8(roots[i:]).Mul(scale)
		x.Store(roots[i:])
		largest = largest.Max(x)
	}
	result := largestLane(largest)
	archsimd.ClearAVXUpperBits()
	return max(math.Float32frombits(result), amplifyRootsPlain(roots[i:], factor))
}

// quantizationNoiseAVX2 is the AVX2 version of [quantizationNoise].
//
// Parameters: refer to quantizationNoise.
func quantizationNoiseAVX2(lines, roots []float32, factor, step float32) float32 {
	var steps [lanes]int32
	last := len(lines) &^ (lanes - 1)
	noise := noiseOfVectors(lines[:last], roots, factor, step, &steps)
	return addQuantizationNoise(noise, lines[last:], roots[last:], factor, step)
}

// noiseOfVectors calculates the noise for groups of eight lines.
//
// Parameters:
//   - lines, roots, factor, step: refer to quantizationNoise.
//   - steps: refer to quantizeRootVectors.
func noiseOfVectors(lines, roots []float32, factor, step float32, steps *[lanes]int32) float32 {
	scale, size, whole := archsimd.BroadcastFloat32x8(factor), archsimd.BroadcastFloat32x8(step), archsimd.BroadcastFloat64x4(firstWhole)
	start := archsimd.BroadcastFloat32x8(firstWhole).AsInt32x8()
	noise := whole.Sub(whole).GetLo()
	smallRoundings, smallPowers := archsimd.LoadFloat32x8(roundings[:]), archsimd.LoadFloat32x8(powers43[:])
	smallest := archsimd.BroadcastInt32x8(lanes - 2) // The last value can be larger by 1 than the first one.
	for i := 0; i < len(lines); i += lanes {
		x := archsimd.LoadFloat32x8(roots[i:]).Mul(scale)
		first := x.Round().ConvertToInt32()
		rounding := smallRoundings.Permute(first.AsUint32x8())
		isLarge := first.Greater(smallest).ToBits() != 0
		if isLarge {
			first.StoreArray(steps)
			lookUp(steps, roundingBits, steps)
			rounding = archsimd.LoadInt32x8Array(steps).AsFloat32x8()
		}
		low := x.GetLo().ConvertToFloat64().Add(whole).Add(rounding.GetLo().ConvertToFloat64())
		high := x.GetHi().ConvertToFloat64().Add(whole).Add(rounding.GetHi().ConvertToFloat64())
		value := archsimd.Float32x8{}.SetLo(low.ConvertToFloat32()).SetHi(high.ConvertToFloat32()).AsInt32x8().Sub(start)
		power := smallPowers.Permute(value.AsUint32x8())
		if isLarge {
			value.StoreArray(steps)
			lookUp(steps, powerBits, steps)
			power = archsimd.LoadInt32x8Array(steps).AsFloat32x8()
		}

		rest := archsimd.LoadFloat32x8(lines[i:]).Abs().Sub(power.Mul(size))
		low, high = rest.GetLo().ConvertToFloat64(), rest.GetHi().ConvertToFloat64()
		pairs := low.Mul(low).ConcatAddPairsGrouped(high.Mul(high))
		sums := pairs.GetLo().Add(pairs.GetHi())
		noise = noise.Add(sums).ConvertToFloat32().ConvertToFloat64().GetLo()
		noise = noise.Add(sums.ConcatPermuteScalars(1, 1, sums)).ConvertToFloat32().ConvertToFloat64().GetLo()
	}
	result := noise.ConvertToFloat32().AsUint32x4().GetElem(0)
	archsimd.ClearAVXUpperBits()
	return math.Float32frombits(result)
}

// highpassAVX2 is the AVX2 version of [highpass].
//
// Parameters: refer to highpass.
func highpassAVX2(out *[granuleSize]float32, samples *[granuleSize + 21]float32) {
	for i := 0; i < len(out); i += lanes {
		x := samples[i:][:21+lanes]
		even, odd := archsimd.LoadFloat32x8(x[10:]), archsimd.Float32x8{}
		for j := 0; j < len(attackFilter); j += 2 {
			sum := archsimd.LoadFloat32x8(x[j:]).Add(archsimd.LoadFloat32x8(x[21-j:]))
			even = even.Add(sum.Mul(archsimd.BroadcastFloat32x8(attackFilter[j])))
			sum = archsimd.LoadFloat32x8(x[j+1:]).Add(archsimd.LoadFloat32x8(x[20-j:]))
			odd = odd.Add(sum.Mul(archsimd.BroadcastFloat32x8(attackFilter[j+1])))
		}
		even.Add(odd).Store(out[i:])
	}
	archsimd.ClearAVXUpperBits()
}
