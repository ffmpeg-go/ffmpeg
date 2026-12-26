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

import "github.com/avsuite-go/ffmpeg/internal/vec"

func init() {
	supported := vec.HasAVX2()
	sortBytes.Add(vec.NameAVX2, sortBytesAVX2, supported)
	sortWords.Add(vec.NameAVX2, sortWordsAVX2, supported)
	addCounts.Add(vec.NameAVX2, addCountsAVX2, supported)
	moveCounts.Add(vec.NameAVX2, moveCountsAVX2, supported)
}

// sortBytesAVX2 is a version of [sortPairs].
//
// Parameters: refer to sortPairs.
func sortBytesAVX2(low, high, a, b []uint8) {
	for len(low) >= 32 && len(high) >= 32 && len(a) >= 32 && len(b) >= 32 {
		v, w := vec.LoadUint8x32(a), vec.LoadUint8x32(b)
		v.Min(w).Store(low)
		v.Max(w).Store(high)
		low, high, a, b = low[32:], high[32:], a[32:], b[32:]
	}
	vec.ClearUpperHalves()
	sortPairs(low, high, a, b)
}

// sortWordsAVX2 is a version of [sortPairs].
//
// Parameters: refer to sortPairs.
func sortWordsAVX2(low, high, a, b []uint16) {
	for len(low) >= 16 && len(high) >= 16 && len(a) >= 16 && len(b) >= 16 {
		v, w := vec.LoadUint16x16(a), vec.LoadUint16x16(b)
		v.Min(w).Store(low)
		v.Max(w).Store(high)
		low, high, a, b = low[16:], high[16:], a[16:], b[16:]
	}
	vec.ClearUpperHalves()
	sortPairs(low, high, a, b)
}

// addCountsAVX2 is a version of [addCountsPlain].
//
// Parameters: refer to addCountsPlain.
func addCountsAVX2(sum, column []uint16) {
	for len(sum) >= 16 && len(column) >= 16 {
		vec.LoadUint16x16(sum).Add(vec.LoadUint16x16(column)).Store(sum)
		sum, column = sum[16:], column[16:]
	}
	vec.ClearUpperHalves()
}

// moveCountsAVX2 is a version of [moveCountsPlain].
//
// Parameters: refer to moveCountsPlain.
func moveCountsAVX2(sum, added, removed []uint16) {
	for len(sum) >= 16 && len(added) >= 16 && len(removed) >= 16 {
		vec.LoadUint16x16(sum).Add(vec.LoadUint16x16(added)).Sub(vec.LoadUint16x16(removed)).Store(sum)
		sum, added, removed = sum[16:], added[16:], removed[16:]
	}
	vec.ClearUpperHalves()
}
