// vector versions of filters that change each value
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
	"encoding/binary"
	"simd/archsimd"
)

func init() {
	supported := archsimd.X86.AVX2()
	limitBytes.Add("avx2", limitBytesAVX2, supported)
	limitWords.Add("avx2", limitWordsAVX2, supported)
	addNoise.Add("avx2", addNoiseAVX2, supported)
	scaleVignette.Add("avx2", scaleVignetteAVX2, supported)
}

// limitBytesAVX2 is a version of [limitRow].
//
// Parameters: refer to limitRow.
func limitBytesAVX2(row []uint8, low, high uint8) {
	smallest, largest := archsimd.BroadcastUint8x32(low), archsimd.BroadcastUint8x32(high)
	for ; len(row) >= 32; row = row[32:] {
		archsimd.LoadUint8x32(row).Max(smallest).Min(largest).Store(row)
	}
	archsimd.ClearAVXUpperBits()
	limitRow(row, low, high)
}

// limitWordsAVX2 is a version of [limitRow].
//
// Parameters: refer to limitRow.
func limitWordsAVX2(row []uint16, low, high uint16) {
	smallest, largest := archsimd.BroadcastUint16x16(low), archsimd.BroadcastUint16x16(high)
	for ; len(row) >= 16; row = row[16:] {
		archsimd.LoadUint16x16(row).Max(smallest).Min(largest).Store(row)
	}
	archsimd.ClearAVXUpperBits()
	limitRow(row, low, high)
}

// addNoiseAVX2 is a version of [addNoisePlain].
//
// Parameters: refer to addNoisePlain.
func addNoiseAVX2(row []uint8, noise []int8) {
	// The addition limits numbers with a sign. Thus the values change to the range from -128 to 127 and back.
	middle := archsimd.BroadcastUint8x32(128)
	for len(row) >= 32 && len(noise) >= 32 {
		v := archsimd.LoadUint8x32(row).Xor(middle).BitsToInt8()
		v.AddSaturated(archsimd.LoadInt8x32(noise)).ToBits().Xor(middle).Store(row)
		row, noise = row[32:], noise[32:]
	}
	archsimd.ClearAVXUpperBits()
	addNoisePlain(row, noise)
}

// scaleVignetteAVX2 is a version of [scaleVignettePlain].
//
// Parameters: refer to scaleVignettePlain.
func scaleVignetteAVX2(row []uint8, factors []float32, middle int, noise *ditherNoise) {
	// The vector has the next 8 states of the generator. A step of 8 states is also a multiplication and an addition.
	var states [8]uint32
	stepFactor, stepAdd := uint32(1), uint32(0)
	for i := range states {
		states[i] = noise.seed*stepFactor + stepAdd
		stepFactor, stepAdd = stepFactor*ditherFactor, stepAdd*ditherFactor+ditherAdd
	}
	seeds, factor, add := archsimd.LoadUint32x8Array(&states), archsimd.BroadcastUint32x8(stepFactor), archsimd.BroadcastUint32x8(stepAdd)
	center, centerFloat := archsimd.BroadcastInt32x8(int32(middle)), archsimd.BroadcastFloat32x8(float32(middle))
	scale, top := archsimd.BroadcastFloat64x4(noise.scale), archsimd.BroadcastInt32x8(255)
	// There is no conversion for numbers without a sign. Thus the seed changes to a number with a sign and back.
	sign, half := archsimd.BroadcastUint32x8(1<<31), archsimd.BroadcastFloat64x4(1<<31)

	order := archsimd.LoadInt8x16Array(&lowOrder)
	for len(row) >= 16 && len(factors) >= 8 {
		v := archsimd.LoadUint8x16(row).ExtendLo8ToUint32().BitsToInt32().Sub(center).ConvertToFloat32()
		v = v.Mul(archsimd.LoadFloat32x8(factors)).Add(centerFloat)
		random := seeds.Xor(sign).BitsToInt32()
		low := v.GetLo().ConvertToFloat64().Add(random.GetLo().ConvertToFloat64().Add(half).Mul(scale)).ConvertToInt32()
		high := v.GetHi().ConvertToFloat64().Add(random.GetHi().ConvertToFloat64().Add(half).Mul(scale)).ConvertToInt32()
		whole := archsimd.Int32x8{}.SetLo(low).SetHi(high).Max(archsimd.Int32x8{}).Min(top)
		words := whole.GetLo().SaturateToUint16Concat(whole.GetHi())
		binary.LittleEndian.PutUint64(row, words.ReshapeToUint8s().PermuteOrZero(order).ReshapeToUint64s().GetElem(0))
		seeds = seeds.Mul(factor).Add(add)
		row, factors = row[8:], factors[8:]
	}
	noise.seed = seeds.GetLo().GetElem(0)
	archsimd.ClearAVXUpperBits()
	scaleVignettePlain(row, factors, middle, noise)
}
