// Random streams for AV1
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

package cbstest

import (
	"math/rand/v2"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/av1"
	"github.com/avsuite-go/ffmpeg/avcodec/cbs"
)

// AV1 makes temporal units with random headers. The first unit has a sequence header.
//
// Parameters:
//   - tb: the current test or benchmark.
//   - seed: a number that selects the stream.
//   - count: the number of temporal units.
func AV1(tb testing.TB, seed uint64, count int) (packets [][]cbs.Unit) {
	const mostRows = 1 << 14 // FFmpeg does not correctly read the sizes of higher tiles.
	g := NewGenerator(tb, avcodec.AV1, seed)
	make := func(kind av1.UnitType, size int, prepare func(o *av1.OBU) bool) cbs.Unit {
		tb.Helper()
		return g.Unit(tb, int(kind), []byte{byte(kind) << 3}, size, func(u *cbs.Unit) bool {
			return prepare == nil || prepare(u.Content.(*av1.OBU))
		})
	}
	for i := range count {
		units := []cbs.Unit{make(av1.TemporalDelimiter, 0, nil)}
		if i == 0 {
			units = append(units, make(av1.SequenceHeader, 60, func(o *av1.OBU) bool {
				h := o.SequenceHeader
				return h != nil && !h.ReducedStillPictureHeader && h.MaxFrameHeightMinus1 < mostRows
			}))
		}
		units = append(units, make(av1.Metadata, 30, nil))
		isKey := i == 0
		for range 1 + g.Random.IntN(2) {
			units = append(units, make(av1.Frame, 300, func(o *av1.OBU) bool {
				// The first frames must fill all references, because the other frames use them.
				h := o.FrameHeader
				if h == nil || h.ShowExistingFrame || h.FrameHeightMinus1 >= mostRows || isKey && (h.FrameType != 0 || h.RefreshFrameFlags != 0xFF) {
					return false
				}
				count := max(h.TileCols*h.TileRows, 1)
				o.TileGroup = &av1.RawTileGroup{TgEnd: count - 1, Tiles: tiles(g.Random, count, h.TileSizeBytesMinus1+1)}
				return true
			}))
			isKey = false
		}
		packets = append(packets, append(units, make(av1.Padding, 5, nil)))
	}
	return packets
}

// tiles makes the data of tiles. The size of a tile, minus one, is before its data. The last tile has no size.
//
// Parameters:
//   - random: gives the data.
//   - count: the number of tiles.
//   - sizeBytes: the number of bytes in a size.
func tiles(random *rand.Rand, count, sizeBytes int) (data []byte) {
	for i := range count {
		size := 1 + random.IntN(40)
		if i < count-1 {
			data = append(data, byte(size-1))
			data = append(data, make([]byte, sizeBytes-1)...)
		}
		for range size {
			data = append(data, byte(random.Uint32()))
		}
	}
	return data
}
