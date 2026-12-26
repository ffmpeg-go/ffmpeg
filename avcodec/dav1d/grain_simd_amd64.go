// dav1d, film grain with vectors
// Copyright © 2018, Niklas Haas
// Copyright © 2018, VideoLAN and dav1d authors
// Copyright © 2018, Two Orioles, LLC
// The file COPYING has the licence.

// Ported to Go from src/filmgrain_tmpl.c in dav1d 1.6.0.

//go:build goexperiment.simd

package dav1d

import (
	"simd/archsimd"

	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

// findIndexesAVX2 is [findIndexes] with vectors.
//
// Parameters: refer to findIndexes.
func findIndexesAVX2[P sample](b *grainBlockOf[P], src, luma []P) {
	// If the number of luma columns is odd, the last sample of chroma has only one luma sample.
	if end := (b.x + b.width) << b.smallX; end > b.lumaWidth || len(luma) < end+32 || len(src) < b.width+16 {
		findIndexes(b, src, luma)
		return
	}
	luma = luma[b.x<<b.smallX:]
	i := b.plane - 1
	one, most := archsimd.BroadcastInt32x8(1), archsimd.BroadcastInt32x8(1<<b.depth-1)
	pair := archsimd.BroadcastInt16x16(1)
	gains := archsimd.BroadcastInt32x8(pixels.JoinFactors(int16(b.chromaLumaGain[i]), int16(b.chromaGain[i]))).AsInt16x16()
	offset := archsimd.BroadcastInt32x8(int32(b.chromaOffset[i]) << (b.depth - 8))
	// find calculates 8 positions from the luma samples and the samples of chroma.
	find := func(index, v archsimd.Int32x8) archsimd.Int32x8 {
		if b.fromLuma {
			return index
		}
		sum := index.Or(v.ShiftAllLeft(16)).AsInt16x16().DotProductPairs(gains)
		return sum.ShiftAllRight(6).Add(offset).Max(archsimd.Int32x8{}).Min(most)
	}
	for x := 0; x < b.width; x += 16 {
		v := loadSamples(src[x:])
		var low, high archsimd.Int32x8
		if b.smallX != 0 {
			low = loadSamples(luma[2*x:]).DotProductPairs(pair).Add(one).ShiftAllRight(1)
			high = loadSamples(luma[2*x+16:]).DotProductPairs(pair).Add(one).ShiftAllRight(1)
		} else {
			all := loadSamples(luma[x:])
			low, high = all.GetLo().ExtendToInt32(), all.GetHi().ExtendToInt32()
		}
		find(low, v.GetLo().ExtendToInt32()).Store(b.indexes[x:])
		find(high, v.GetHi().ExtendToInt32()).Store(b.indexes[x+8:])
	}
	archsimd.ClearAVXUpperBits()
}

// addNoiseAVX2 is [addNoise] with vectors.
//
// Parameters: refer to addNoise.
func addNoiseAVX2[P sample](b *grainBlockOf[P], dst, src []P, noise *[grainBlock]int16) {
	if len(src) < b.width+16 {
		addNoise(b, dst, src, noise)
		return
	}
	shift := uint(b.scaleShift)
	// The second factor of each pair adds the number for the correct rounding.
	one, round := archsimd.BroadcastInt16x16(1), archsimd.BroadcastInt16x16(1<<shift>>1)
	unused := archsimd.BroadcastUint32x8(uint32(shift))
	least, most := archsimd.BroadcastInt16x16(int16(b.least)), archsimd.BroadcastInt16x16(int16(b.most))
	for x := 0; x < b.width; x += 16 {
		scale, change := archsimd.LoadInt16x16(b.scales[x:]), archsimd.LoadInt16x16(noise[x:])
		low := change.InterleaveLoGrouped(one).DotProductPairs(scale.InterleaveLoGrouped(round))
		high := change.InterleaveHiGrouped(one).DotProductPairs(scale.InterleaveHiGrouped(round))
		change = low.ShiftRight(unused).SaturateToInt16ConcatGrouped(high.ShiftRight(unused))
		storeSamples(dst[x:], loadSamples(src[x:]).Add(change).Max(least).Min(most), most, b.width-x)
	}
	archsimd.ClearAVXUpperBits()
}
