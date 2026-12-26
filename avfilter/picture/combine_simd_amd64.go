// Vector code for the filters that combine or compare pictures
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
	mergeMaskedBytes.Add("avx2", mergeMaskedAVX2, supported)
	selectBytes.Add("avx2", selectBytesAVX2, supported)
	sumByteBlocks.Add("avx2", sumByteBlocksAVX2, supported)
	if supported {
		addQuickBlends()
	}
}

// divideBy255 divides values by 255. The values must be less than 65535.
//
// Parameters:
//   - v: the values.
func divideBy255(v archsimd.Uint16x16) archsimd.Uint16x16 {
	return v.Add(v.ShiftAllRight(8)).Add(archsimd.BroadcastUint16x16(1)).ShiftAllRight(8)
}

// mergeMaskedAVX2 is [mergeMasked] with vectors.
//
// Parameters: refer to mergeMasked.
func mergeMaskedAVX2(dst []uint8, inputs [][]uint8, depth int) {
	base, overlay, mask := threeRows(dst, inputs)
	done := 0
	if depth == 8 {
		limit, half := archsimd.BroadcastUint16x16(255), archsimd.BroadcastUint16x16(127)
		for ; done+16 <= len(dst); done += 16 {
			m := archsimd.LoadUint8x16(mask[done:]).ExtendToUint16()
			a := archsimd.LoadUint8x16(base[done:]).ExtendToUint16().Mul(limit.Sub(m))
			b := archsimd.LoadUint8x16(overlay[done:]).ExtendToUint16().Mul(m)
			v := divideBy255(a.Add(b).Add(half))
			lowBytes(v.GetLo(), v.GetHi()).Store(dst[done:])
		}
	}
	archsimd.ClearAVXUpperBits()
	mergeMasked(dst[done:], [][]uint8{base[done:], overlay[done:], mask[done:]}, depth)
}

// selectBytesAVX2 is [selectByThreshold] with vectors.
//
// Parameters: refer to selectByThreshold.
func selectBytesAVX2(dst []uint8, inputs [][]uint8, depth int) {
	source, threshold, low := threeRows(dst, inputs)
	high := inputs[3][:len(dst)]
	done := 0
	for ; done+32 <= len(dst); done += 32 {
		v, limit := archsimd.LoadUint8x32(source[done:]), archsimd.LoadUint8x32(threshold[done:])
		isLow := v.Max(limit).Equal(limit)
		archsimd.LoadUint8x32(low[done:]).IfElse(isLow, archsimd.LoadUint8x32(high[done:])).Store(dst[done:])
	}
	archsimd.ClearAVXUpperBits()
	selectByThreshold(dst[done:], [][]uint8{source[done:], threshold[done:], low[done:], high[done:]}, depth)
}

// sumByteBlocksAVX2 is [sumBlocks] with vectors. It calculates four blocks at the same time.
//
// Parameters: refer to sumBlocks.
func sumByteBlocksAVX2(sums []blockSums, a, b [4][]uint8) {
	var parts [4][8]int32 // Each block has two adjacent parts for each sum.
	one := archsimd.BroadcastInt16x16(1)
	done := 0
	for ; done+4 <= len(sums); done += 4 {
		zero := archsimd.BroadcastInt32x8(0)
		first, second, squares, products := zero, zero, zero, zero
		for y := range a {
			v := archsimd.LoadUint8x16(a[y][4*done:]).ExtendToUint16().BitsToInt16()
			w := archsimd.LoadUint8x16(b[y][4*done:]).ExtendToUint16().BitsToInt16()
			first, second = first.Add(v.DotProductPairs(one)), second.Add(w.DotProductPairs(one))
			squares = squares.Add(v.DotProductPairs(v)).Add(w.DotProductPairs(w))
			products = products.Add(v.DotProductPairs(w))
		}
		first.StoreArray(&parts[0])
		second.StoreArray(&parts[1])
		squares.StoreArray(&parts[2])
		products.StoreArray(&parts[3])
		for i := range 4 {
			sum := func(p *[8]int32) int { return int(p[2*i]) + int(p[2*i+1]) }
			to := &sums[done+i]
			to.first, to.second, to.squares, to.products = sum(&parts[0]), sum(&parts[1]), sum(&parts[2]), sum(&parts[3])
		}
	}
	archsimd.ClearAVXUpperBits()
	for i := range a {
		a[i], b[i] = a[i][4*done:], b[i][4*done:]
	}
	sumBlocks(sums[done:], a, b)
}

// blendVectors makes a [quickBlend] from a function for vectors.
//
// Parameters:
//   - f: the function.
func blendVectors(f func(a, b archsimd.Uint8x32) archsimd.Uint8x32) quickBlend {
	return func(dst, a, b []uint8) int {
		done := 0
		for ; done+32 <= len(dst); done += 32 {
			f(archsimd.LoadUint8x32(a[done:]), archsimd.LoadUint8x32(b[done:])).Store(dst[done:])
		}
		archsimd.ClearAVXUpperBits()
		return done
	}
}

// addQuickBlends adds the modes that are simple for vectors.
func addQuickBlends() {
	type vector = archsimd.Uint8x32
	difference := func(a, b vector) vector { return a.Max(b).Sub(a.Min(b)) }
	// The complement of a value is 255 minus the value.
	multiply := func(a, b vector) vector {
		low := divideBy255(a.GetLo().ExtendToUint16().Mul(b.GetLo().ExtendToUint16()))
		high := divideBy255(a.GetHi().ExtendToUint16().Mul(b.GetHi().ExtendToUint16()))
		return a.SetLo(lowBytes(low.GetLo(), low.GetHi())).SetHi(lowBytes(high.GetLo(), high.GetHi()))
	}
	// shifted changes unsigned values to signed values. Thus a signed operation has its limits at 0 and 255.
	shifted := func(v vector) archsimd.Int8x32 { return v.Xor(archsimd.BroadcastUint8x32(128)).BitsToInt8() }
	for name, f := range map[string]func(a, b vector) vector{
		"addition":   func(a, b vector) vector { return a.AddSaturated(b) },
		"and":        func(a, b vector) vector { return a.And(b) },
		"average":    func(a, b vector) vector { return a.Not().Average(b.Not()).Not() }, // The method Average rounds up.
		"darken":     func(a, b vector) vector { return a.Min(b) },
		"difference": difference,
		"extremity":  func(a, b vector) vector { return difference(a.Not(), b) },
		"grainextract": func(a, b vector) vector {
			return shifted(shifted(a).SubSaturated(shifted(b)).ToBits()).ToBits()
		},
		"grainmerge": func(a, b vector) vector {
			return shifted(shifted(a).AddSaturated(shifted(b)).ToBits()).ToBits()
		},
		"lighten":  func(a, b vector) vector { return a.Max(b) },
		"multiply": multiply,
		"negation": func(a, b vector) vector { return difference(a.Not(), b).Not() },
		"or":       func(a, b vector) vector { return a.Or(b) },
		"phoenix":  func(a, b vector) vector { return difference(a, b).Not() },
		"screen":   func(a, b vector) vector { return multiply(a.Not(), b.Not()).Not() },
		"subtract": func(a, b vector) vector { return a.SubSaturated(b) },
		"xor":      func(a, b vector) vector { return a.Xor(b) },
	} {
		quickBlends[name] = blendVectors(f)
	}
	quickBlends["addition128"], quickBlends["difference128"] = quickBlends["grainmerge"], quickBlends["grainextract"]
}
