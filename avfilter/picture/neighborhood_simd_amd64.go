// vector versions of the neighbor filters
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

import "simd/archsimd"

func init() {
	supported := archsimd.X86.AVX2()
	sumProducts.Add("avx2", sumProductsAVX2, supported)
	scaleSums.Add("avx2", scaleSumsAVX2, supported)
	magnitudes.Add("avx2", magnitudesAVX2, supported)
	compass.Add("avx2", compassAVX2, supported)
	smallest.Add("avx2", smallestAVX2, supported)
	largest.Add("avx2", largestAVX2, supported)
	decreaseToMean.Add("avx2", decreaseAVX2, supported)
	increaseToMean.Add("avx2", increaseAVX2, supported)
}

// integers returns 8 values of a row with 32 bits.
//
// Parameters:
//   - row: the values.
func integers(row []uint16) archsimd.Int32x8 {
	return archsimd.LoadUint16x8(row).ExtendToUint32().BitsToInt32()
}

// sumProductsAVX2 is a version of [sumProductsPlain].
//
// Parameters: refer to sumProductsPlain.
func sumProductsAVX2(sums []int32, rows [][]uint16, weights []int32) {
	if len(sums) < 8 {
		sumProductsPlain(sums, rows, weights)
		return
	}
	for x := 0; x < len(sums); x += 8 {
		x = min(x, len(sums)-8) // The last vector can contain some values a second time.
		sum := archsimd.Int32x8{}
		for i, row := range rows {
			sum = sum.Add(integers(row[x:]).Mul(archsimd.BroadcastInt32x8(weights[i])))
		}
		sum.Store(sums[x:])
	}
	archsimd.ClearAVXUpperBits()
}

// resultScale converts numbers to values: it multiplies them, adds a number, and applies the limits.
type resultScale struct{ scale, bias, high archsimd.Float32x8 }

// newResultScale returns the conversion for the parameters.
//
// Parameters:
//   - scale, bias: the factor, and the number to add.
//   - limit: the largest value.
func newResultScale(scale, bias, limit float32) resultScale {
	return resultScale{archsimd.BroadcastFloat32x8(scale), archsimd.BroadcastFloat32x8(bias), archsimd.BroadcastFloat32x8(limit)}
}

// store converts 8 numbers.
//
// Parameters:
//   - dst: receives the values.
//   - v: the numbers.
func (r *resultScale) store(dst []uint16, v archsimd.Float32x8) {
	whole := v.Mul(r.scale).Add(r.bias).Max(archsimd.Float32x8{}).Min(r.high).ConvertToInt32()
	whole.GetLo().SaturateToUint16Concat(whole.GetHi()).Store(dst)
}

// scaleSumsAVX2 is a version of [scaleSumsPlain].
//
// Parameters: refer to scaleSumsPlain.
func scaleSumsAVX2(dst []uint16, sums []int32, scale, bias, limit float32) {
	factor, offset, half := archsimd.BroadcastFloat32x8(scale), archsimd.BroadcastFloat32x8(bias), archsimd.BroadcastFloat32x8(0.5)
	high := archsimd.BroadcastFloat32x8(limit)
	for len(dst) >= 8 && len(sums) >= 8 {
		v := archsimd.LoadInt32x8(sums).ConvertToFloat32().Mul(factor).Add(offset).Add(half)
		whole := v.Max(archsimd.Float32x8{}).Min(high).ConvertToInt32()
		whole.GetLo().SaturateToUint16Concat(whole.GetHi()).Store(dst)
		dst, sums = dst[8:], sums[8:]
	}
	archsimd.ClearAVXUpperBits()
	scaleSumsPlain(dst, sums, scale, bias, limit)
}

// magnitudesAVX2 is a version of [magnitudesPlain].
//
// Parameters: refer to magnitudesPlain.
func magnitudesAVX2(dst []uint16, a, b []int32, unit, scale, bias, limit float32) {
	factor, result := archsimd.BroadcastFloat32x8(unit), newResultScale(scale, bias, limit)
	for len(dst) >= 8 && len(a) >= 8 && len(b) >= 8 {
		x := archsimd.LoadInt32x8(a).ConvertToFloat32().Mul(factor)
		y := archsimd.LoadInt32x8(b).ConvertToFloat32().Mul(factor)
		result.store(dst, x.Mul(x).Add(y.Mul(y)).Sqrt())
		dst, a, b = dst[8:], a[8:], b[8:]
	}
	archsimd.ClearAVXUpperBits()
	magnitudesPlain(dst, a, b, unit, scale, bias, limit)
}

// compassAVX2 is a version of [compassPlain].
//
// Parameters: refer to compassPlain.
func compassAVX2(dst []uint16, around *[8][]uint16, scale, bias, limit float32) {
	if len(dst) < 8 {
		compassPlain(dst, around, scale, bias, limit)
		return
	}
	result := newResultScale(scale, bias, limit)
	for x := 0; x < len(dst); x += 8 {
		x = min(x, len(dst)-8) // The last vector can contain some values a second time.
		first, second := integers(around[0][x:]), integers(around[1][x:])
		total, largest := first.Add(second), archsimd.Int32x8{}
		for i := 2; i < 10; i++ {
			third := integers(around[i%8][x:])
			largest = largest.Max(first.Add(second).Add(third))
			if first, second = second, third; i < 8 {
				total = total.Add(third)
			}
		}
		sum := largest.ShiftAllLeft(3).Sub(total.ShiftAllLeft(1).Add(total))
		result.store(dst[x:], sum.ConvertToFloat32())
	}
	archsimd.ClearAVXUpperBits()
}

// smallestAVX2 is a version of [smallestPlain].
//
// Parameters: refer to [neighborFunction].
func smallestAVX2(dst, center []uint16, around [][]uint16, threshold, limit int) {
	if len(dst) < 16 {
		smallestPlain(dst, center, around, threshold, limit)
		return
	}
	change := archsimd.BroadcastUint16x16(uint16(threshold))
	for x := 0; x < len(dst); x += 16 {
		x = min(x, len(dst)-16) // The last vector can contain some values a second time.
		v := archsimd.LoadUint16x16(center[x:])
		result := v
		for _, row := range around {
			result = result.Min(archsimd.LoadUint16x16(row[x:]))
		}
		result.Max(v.SubSaturated(change)).Store(dst[x:])
	}
	archsimd.ClearAVXUpperBits()
}

// largestAVX2 is a version of [largestPlain].
//
// Parameters: refer to [neighborFunction].
func largestAVX2(dst, center []uint16, around [][]uint16, threshold, limit int) {
	if len(dst) < 16 {
		largestPlain(dst, center, around, threshold, limit)
		return
	}
	change, high := archsimd.BroadcastUint16x16(uint16(threshold)), archsimd.BroadcastUint16x16(uint16(limit))
	for x := 0; x < len(dst); x += 16 {
		x = min(x, len(dst)-16) // The last vector can contain some values a second time.
		v := archsimd.LoadUint16x16(center[x:])
		result := v
		for _, row := range around {
			result = result.Max(archsimd.LoadUint16x16(row[x:]))
		}
		result.Min(v.AddSaturated(change).Min(high)).Store(dst[x:])
	}
	archsimd.ClearAVXUpperBits()
}

// meansOf returns the mean values of the neighbors for 8 values.
//
// Parameters:
//   - around: the neighbors.
//   - x: the position of the first value.
func meansOf(around [][]uint16, x int) archsimd.Uint16x8 {
	sum := archsimd.Int32x8{}
	for _, row := range around {
		sum = sum.Add(integers(row[x:]))
	}
	sum = sum.ShiftAllRight(3)
	return sum.GetLo().SaturateToUint16Concat(sum.GetHi())
}

// decreaseAVX2 is a version of [decreasePlain].
//
// Parameters: refer to [neighborFunction].
func decreaseAVX2(dst, center []uint16, around [][]uint16, threshold, limit int) {
	if len(dst) < 8 {
		decreasePlain(dst, center, around, threshold, limit)
		return
	}
	change := archsimd.BroadcastUint16x8(uint16(threshold))
	for x := 0; x < len(dst); x += 8 {
		x = min(x, len(dst)-8) // The last vector can contain some values a second time.
		v := archsimd.LoadUint16x8(center[x:])
		meansOf(around, x).Min(v).Max(v.SubSaturated(change)).Store(dst[x:])
	}
	archsimd.ClearAVXUpperBits()
}

// increaseAVX2 is a version of [increasePlain].
//
// Parameters: refer to [neighborFunction].
func increaseAVX2(dst, center []uint16, around [][]uint16, threshold, limit int) {
	if len(dst) < 8 {
		increasePlain(dst, center, around, threshold, limit)
		return
	}
	change, high := archsimd.BroadcastUint16x8(uint16(threshold)), archsimd.BroadcastUint16x8(uint16(limit))
	for x := 0; x < len(dst); x += 8 {
		x = min(x, len(dst)-8) // The last vector can contain some values a second time.
		v := archsimd.LoadUint16x8(center[x:])
		meansOf(around, x).Max(v).Min(v.AddSaturated(change).Min(high)).Store(dst[x:])
	}
	archsimd.ClearAVXUpperBits()
}
