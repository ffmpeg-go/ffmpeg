// H.264: arithmetic decoding in programs without assembly code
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

//go:build !ffasm || !goexperiment.simd || !amd64

package h264

// positions is [arithmetic.positionsPlain].
//
// Parameters: refer to positionsPlain.
func (a *arithmetic) positions(significant, last int, offsets, ends []uint8, to *[64]uint8) int {
	return a.positionsPlain(significant, last, offsets, ends, to)
}

// levels is [arithmetic.levelsPlain].
//
// Parameters: refer to levelsPlain.
func (a *arithmetic) levels(context int, tables *levelTables, to []int32) {
	a.levelsPlain(context, tables, to)
}
