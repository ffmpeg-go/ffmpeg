// Codes for the coefficients
// Copyright (c) 2000, 2001 Fabrice Bellard
// Copyright (c) 2002-2004 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libavcodec/rl.c, libavcodec/rl.h and libavcodec/ituh263dec.c in FFmpeg 9.1.

package mpegdec

import (
	"sync"

	"github.com/avsuite-go/ffmpeg/avcodec/mpegtables"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// These constants are for the result of a code in a [runTable].
const (
	runMask    = 127    // The number of the zeros plus one.
	lastRun    = 1 << 7 // The coefficient is the last one of the block.
	levelShift = 8      // The level starts at this bit.
	badRun     = -1     // The code is not in the table.
	escapeRun  = 1      // The numbers do not have a code in the table. The level is zero.
	firstBits  = 9      // The number of bits in the first step of a search.
)

// runTable has the codes for the coefficients. A code gives the zeros before a coefficient, and its value.
type runTable struct {
	*bitio.VLC
	// The largest values with a code. The first index is 1 for the last coefficient of a block.
	mostLevel [2][64]uint8 // For each number of zeros.
	mostRun   [2][65]uint8 // For each level.
}

// newRunTable returns a table.
//
// Parameters:
//   - codes: the codes. The code after the last pair of numbers is the escape code.
//   - runs, levels: the numbers for each code.
//   - firstLast: the index of the first code for a last coefficient.
func newRunTable(codes []bitio.Code, runs, levels []uint8, firstLast int) *runTable {
	t := new(runTable)
	for i := range codes {
		if i == len(runs) {
			codes[i].Symbol = escapeRun
			break
		}
		last := 0
		if i >= firstLast {
			last = 1
		}
		run, level := runs[i], levels[i]
		codes[i].Symbol = int32(level)<<levelShift | int32(last*lastRun) | int32(run) + 1
		t.mostLevel[last][run] = max(t.mostLevel[last][run], level)
		t.mostRun[last][level] = max(t.mostRun[last][level], run)
	}
	t.VLC = bitio.MustVLC(firstBits, codes)
	return t
}

// escapeCode is the escape code of H.263 and MPEG-4.
var escapeCode = mpegtables.Code{Bits: 3, Length: 7}

// These are the tables of H.263 and MPEG-4.
var (
	interRuns = sync.OnceValue(func() *runTable {
		return newRunTable(mpegtables.List(append(mpegtables.InterRunCodes[:], escapeCode)), mpegtables.InterRuns[:], mpegtables.InterLevels[:], 58)
	})
	advancedRuns = sync.OnceValue(func() *runTable {
		return newRunTable(mpegtables.List(append(mpegtables.AdvancedRunCodes[:], escapeCode)), mpegtables.AdvancedRuns[:],
			mpegtables.AdvancedLevels[:], 58)
	})
)

// scale changes a level to a coefficient.
//
// Parameters:
//   - level: the level with its sign.
//   - multiplier, offset: the numbers for the quantizer.
func scale(level, multiplier, offset int) int16 {
	switch {
	case level > 0:
		return int16(int16(level)*int16(multiplier) + int16(offset))
	case level < 0:
		return int16(int16(level)*int16(multiplier) - int16(offset))
	}
	return 0
}
