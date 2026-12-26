// Codes and codebooks for Sorenson Video 1
// Copyright (c) 2002 The Xine project
// Copyright (c) 2002 The FFmpeg project
// Copyright (C) 2003 The FFmpeg project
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

// Ported to Go from libavcodec/svq1.c and libavcodec/svq1_cb.h and libavcodec/svq1_vlc.h in FFmpeg 9.1.

package svq1

import (
	_ "embed"
	"sync"

	"github.com/avsuite-go/ffmpeg/avcodec/mpegtables"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

const (
	// levels is the number of sizes that a vector can have.
	levels = 6
	// bookLevels is the number of sizes that have codebooks. A larger vector has only a mean.
	bookLevels = 4
	// mostStages is the largest number of codebook entries that are added to a vector.
	mostStages = 6
	// bookSize is the number of entries for each stage.
	bookSize = 16
)

// code is a code of a table. The functions of [mpegtables] use it.
type code struct {
	Bits   uint16
	Length uint8
}

// The codes for the number of stages plus one, for each size of a vector.
var (
	intraStageCodes = [levels][8]code{
		{{1, 5}, {1, 1}, {3, 3}, {2, 3}, {3, 4}, {2, 4}, {0, 5}, {1, 4}},
		{{1, 4}, {3, 2}, {5, 3}, {4, 3}, {3, 3}, {2, 3}, {0, 4}, {1, 3}},
		{{1, 5}, {1, 1}, {3, 3}, {0, 5}, {3, 4}, {2, 3}, {2, 4}, {1, 4}},
		{{1, 6}, {1, 1}, {1, 2}, {0, 6}, {3, 4}, {2, 4}, {1, 5}, {1, 4}},
		{{1, 6}, {1, 1}, {1, 2}, {3, 5}, {2, 5}, {0, 6}, {1, 5}, {1, 3}},
		{{1, 7}, {1, 1}, {1, 2}, {1, 3}, {1, 4}, {1, 6}, {0, 7}, {1, 5}},
	}
	interStageCodes = [levels][8]code{
		{{3, 2}, {5, 3}, {4, 3}, {3, 3}, {2, 3}, {1, 3}, {1, 4}, {0, 4}},
		{{3, 2}, {5, 3}, {4, 3}, {3, 3}, {2, 3}, {1, 3}, {1, 4}, {0, 4}},
		{{1, 1}, {3, 3}, {2, 3}, {3, 4}, {2, 4}, {1, 4}, {1, 5}, {0, 5}},
		{{1, 1}, {3, 3}, {2, 3}, {3, 4}, {2, 4}, {1, 4}, {1, 5}, {0, 5}},
		{{1, 1}, {3, 3}, {2, 3}, {3, 4}, {2, 4}, {1, 4}, {1, 5}, {0, 5}},
		{{1, 1}, {1, 2}, {1, 3}, {3, 5}, {2, 5}, {1, 5}, {1, 6}, {0, 6}},
	}
)

// typeCodes has the codes for the type of a macroblock.
var typeCodes = [4]code{{1, 1}, {1, 2}, {1, 3}, {0, 3}}

// tableData has the codebooks for vectors without a reference and then for vectors with one. The sizes are in ascending order.
// After them are the codes for the mean of a vector without a reference, and of a vector with one. An item has 16 bits for the
// code and 8 bits for its length.
//
//go:embed tables.bin
var tableData []byte

// vectorTables has the tables for the vectors of one type.
type vectorTables struct {
	stages [levels]*bitio.VLC // The number of stages plus one.
	means  *bitio.VLC
	books  [bookLevels][]byte // The numbers have a sign.
}

// tables has the tables of the decoder.
type tables struct {
	types, vectors *bitio.VLC
	intra, inter   vectorTables
}

// newTables makes the tables when the first stream needs them.
var newTables = sync.OnceValue(func() *tables {
	t := &tables{
		types:   bitio.MustVLC(3, mpegtables.List(typeCodes[:])),
		vectors: bitio.MustVLC(7, mpegtables.List(mpegtables.VectorCodes[:])),
	}
	b := bitio.NewBytes(tableData)
	for _, v := range []*vectorTables{&t.intra, &t.inter} {
		for level := range v.books {
			width, height := vectorSize(level)
			v.books[level] = b.Next(mostStages * bookSize * width * height)
		}
	}
	readMeans := func(count int) *bitio.VLC {
		codes := make([]bitio.Code, count)
		for i := range codes {
			codes[i] = bitio.Code{Bits: uint32(b.Little16()), Length: int(b.Byte()), Symbol: int32(i)}
		}
		return bitio.MustVLC(9, codes)
	}
	t.intra.means, t.inter.means = readMeans(256), readMeans(512)
	for level := range levels {
		t.intra.stages[level] = bitio.MustVLC(4, mpegtables.List(intraStageCodes[level][:]))
		t.inter.stages[level] = bitio.MustVLC(3, mpegtables.List(interStageCodes[level][:]))
	}
	return t
})

// vectorSize returns the number of columns and rows of a vector.
//
// Parameters:
//   - level: the number of the size, from 0 for 4x2 pixels to 5 for 16x16 pixels.
func vectorSize(level int) (width, height int) { return 1 << ((4 + level) / 2), 1 << ((3 + level) / 2) }
