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

//go:build goexperiment.simd && (amd64 || arm64)

package picture

import (
	"encoding/binary"

	"github.com/avsuite-go/ffmpeg/internal/vec"
)

func init() {
	supported := vec.HasAVX2()
	limitBytes.Add(vec.NameAVX2, limitBytesAVX2, supported)
	limitWords.Add(vec.NameAVX2, limitWordsAVX2, supported)
	addNoise.Add(vec.NameAVX2, addNoiseAVX2, supported)
	scaleVignette.Add(vec.NameAVX2, scaleVignetteAVX2, supported)
}

// limitBytesAVX2 is a version of [limitRow].
//
// Parameters: refer to limitRow.
func limitBytesAVX2(row []uint8, low, high uint8) {
	smallest, largest := vec.BroadcastUint8x32(low), vec.BroadcastUint8x32(high)
	for ; len(row) >= 32; row = row[32:] {
		vec.LoadUint8x32(row).Max(smallest).Min(largest).Store(row)
	}
	vec.ClearUpperHalves()
	limitRow(row, low, high)
}

// limitWordsAVX2 is a version of [limitRow].
//
// Parameters: refer to limitRow.
func limitWordsAVX2(row []uint16, low, high uint16) {
	smallest, largest := vec.BroadcastUint16x16(low), vec.BroadcastUint16x16(high)
	for ; len(row) >= 16; row = row[16:] {
		vec.LoadUint16x16(row).Max(smallest).Min(largest).Store(row)
	}
	vec.ClearUpperHalves()
	limitRow(row, low, high)
}

// addNoiseAVX2 is a version of [addNoisePlain].
//
// Parameters: refer to addNoisePlain.
func addNoiseAVX2(row []uint8, noise []int8) {
	// The addition limits numbers with a sign. Thus the values change to the range from -128 to 127 and back.
	middle := vec.BroadcastUint8x32(128)
	for len(row) >= 32 && len(noise) >= 32 {
		v := vec.LoadUint8x32(row).Xor(middle).BitsToInt8()
		v.AddSaturated(vec.LoadInt8x32(noise)).ToBits().Xor(middle).Store(row)
		row, noise = row[32:], noise[32:]
	}
	vec.ClearUpperHalves()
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
	seeds, factor, add := vec.LoadUint32x8Array(&states), vec.BroadcastUint32x8(stepFactor), vec.BroadcastUint32x8(stepAdd)
	center, centerFloat := vec.BroadcastInt32x8(int32(middle)), vec.BroadcastFloat32x8(float32(middle))
	scale, top := vec.BroadcastFloat64x4(noise.scale), vec.BroadcastInt32x8(255)
	// There is no conversion for numbers without a sign. Thus the seed changes to a number with a sign and back.
	sign, half := vec.BroadcastUint32x8(1<<31), vec.BroadcastFloat64x4(1<<31)

	order := vec.LoadInt8x16Array(&lowOrder)
	for len(row) >= 16 && len(factors) >= 8 {
		v := vec.LoadUint8x16(row).ExtendLo8ToUint32().BitsToInt32().Sub(center).ConvertToFloat32()
		v = v.Mul(vec.LoadFloat32x8(factors)).Add(centerFloat)
		random := seeds.Xor(sign).BitsToInt32()
		low := v.GetLo().ConvertToFloat64().Add(random.GetLo().ConvertToFloat64().Add(half).Mul(scale)).ConvertToInt32()
		high := v.GetHi().ConvertToFloat64().Add(random.GetHi().ConvertToFloat64().Add(half).Mul(scale)).ConvertToInt32()
		whole := vec.Int32x8{}.SetLo(low).SetHi(high).Max(vec.Int32x8{}).Min(top)
		words := whole.GetLo().SaturateToUint16Concat(whole.GetHi())
		binary.LittleEndian.PutUint64(row, words.ReshapeToUint8s().PermuteOrZero(order).ReshapeToUint64s().GetElem(0))
		seeds = seeds.Mul(factor).Add(add)
		row, factors = row[8:], factors[8:]
	}
	noise.seed = seeds.GetLo().GetElem(0)
	vec.ClearUpperHalves()
	scaleVignettePlain(row, factors, middle, noise)
}
