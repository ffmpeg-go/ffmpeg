// The comparison of fields, with vectors.
// Copyright (c) 2012 Fredrik Mellbin
// Copyright (c) 2013 Clément Bœsch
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

// Ported to Go from libavfilter/vf_fieldmatch.c in FFmpeg 9.1.

//go:build goexperiment.simd && (amd64 || arm64)

package picture

import (
	"github.com/avsuite-go/ffmpeg/internal/pixels"
	"github.com/avsuite-go/ffmpeg/internal/vec"
)

func init() {
	supported := vec.HasAVX2()
	absoluteDifferences.Add(vec.NameAVX2, absoluteDifferencesAVX2, supported)
	findCombs.Add(vec.NameAVX2, findCombsAVX2, supported)
}

// absoluteDifferencesAVX2 is a version of [absoluteDifferencesPlain].
//
// Parameters: refer to absoluteDifferencesPlain.
func absoluteDifferencesAVX2(dst, a, b []uint8) {
	for ; len(dst) >= 32; dst, a, b = dst[32:], a[32:], b[32:] {
		first, second := vec.LoadUint8x32(a), vec.LoadUint8x32(b)
		first.Max(second).Sub(first.Min(second)).Store(dst)
	}
	vec.ClearUpperHalves()
	absoluteDifferencesPlain(dst, a, b)
}

// findCombsAVX2 is a version of [findCombsPlain].
//
// Parameters: refer to findCombsPlain.
func findCombsAVX2(mask []uint8, rows *[5][]uint8, threshold int) {
	limit, sumLimit, one := vec.BroadcastInt16x16(int16(threshold)), vec.BroadcastInt16x16(int16(6*threshold)), vec.BroadcastUint16x16(255)
	x := 0
	for ; x+16 <= len(mask); x += 16 {
		v, above, below := bytesToWords(rows[2][x:]), bytesToWords(rows[1][x:]), bytesToWords(rows[3][x:])
		fromAbove, fromBelow := v.Sub(above), v.Sub(below)
		// 4*v - 3*(above+below) is the sum of the two differences, three times, minus two times the value.
		sums := fromAbove.Add(fromBelow)
		sums = sums.Add(sums).Add(sums).Sub(v.Add(v)).Add(bytesToWords(rows[0][x:])).Add(bytesToWords(rows[4][x:]))
		combed := fromAbove.Abs().Greater(limit).And(fromBelow.Abs().Greater(limit)).And(sums.Abs().Greater(sumLimit))
		pixels.ToBytes(combed.ToInt16x16().ToBits().And(one)).Store(mask[x:])
	}
	vec.ClearUpperHalves()
	var rest [5][]uint8
	for i, row := range rows {
		rest[i] = row[x:]
	}
	findCombsPlain(mask[x:], &rest, threshold)
}
