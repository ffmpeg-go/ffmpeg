// Random streams for the tests
// Copyright (c) 2000, 2001 Fabrice Bellard
// Copyright (c) 2002-2010 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libavcodec/mpeg4videoenc.c and libavcodec/ituh263enc.c in FFmpeg 9.1.

package mpegdec

import (
	"math/rand/v2"

	"github.com/avsuite-go/ffmpeg/avcodec/mpegtables"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// randomWriter writes the parts of a macroblock that are common to the formats. The contents are random, but correct.
type randomWriter struct {
	bitio.Writer
	random *rand.Rand
	rate   int // The writer adds up to this number of coefficients to a block.
}

// newRandomWriter returns a writer.
//
// Parameters:
//   - seed: the start of the random numbers.
func newRandomWriter(seed uint64) *randomWriter {
	w := &randomWriter{random: rand.New(rand.NewPCG(seed, 4))}
	w.rate = 1 + w.random.IntN(8)
	return w
}

// randomType is the information about a macroblock for the next parts of a slice.
type randomType struct {
	isSkipped, isIntra, hasQuantizer, hasFour, isGlobal, hasMeans bool
	chroma, luma                                                  int // The blocks with coefficients.
}

// chance is true one time in n.
//
// Parameters:
//   - n: the number.
func (w *randomWriter) chance(n int) bool { return w.random.IntN(n) == 0 }

// flag writes a random bit that is one time in n true, and returns it.
//
// Parameters:
//   - n: the number.
func (w *randomWriter) flag(n int) bool {
	v := w.chance(n)
	w.Flag(v)
	return v
}

// noise writes random bits.
//
// Parameters:
//   - size: the number of bits, less than 32.
func (w *randomWriter) noise(size int) { w.Bits(size, w.random.Uint32()&(1<<size-1)) }

// pick writes a random code and returns its index. Codes with the length zero do not exist.
//
// Parameters:
//   - codes: the codes.
func (w *randomWriter) pick(codes []mpegtables.Code) int {
	for {
		if i := w.random.IntN(len(codes)); codes[i].Length != 0 {
			codes[i].Write(&w.Writer)
			return i
		}
	}
}

// vectorPart writes a random part of a vector.
//
// Parameters:
//   - size: the number of the additional bits plus one.
func (w *randomWriter) vectorPart(size int) {
	i := 0
	if w.chance(3) {
		i = w.random.IntN(len(mpegtables.VectorCodes))
	} else {
		i = w.random.IntN(6) // Most vectors are short.
	}
	if mpegtables.VectorCodes[i].Write(&w.Writer); i > 0 {
		w.noise(size)
	}
}

// vector writes a random vector.
//
// Parameters:
//   - size: refer to vectorPart.
func (w *randomWriter) vector(size int) {
	w.vectorPart(size)
	w.vectorPart(size)
}

// lumaPattern writes the pattern of the luma blocks.
//
// Parameters:
//   - t: gets the pattern.
func (w *randomWriter) lumaPattern(t *randomType) {
	if t.luma = w.pick(mpegtables.LumaPatternCodes[:]); !t.isIntra {
		t.luma ^= 15
	}
}

// coefficients writes a random block.
//
// Parameters:
//   - codes: the codes. The last one is the escape code.
//   - runs: the number of zeros for each code.
//   - firstLast: the index of the first code for a last coefficient.
//   - at: the position of the first coefficient.
//   - escape: writes the escape code with the number of zeros and a coefficient.
func (w *randomWriter) coefficients(codes []mpegtables.Code, runs []uint8, firstLast, at int, escape func(isLast bool, run int)) {
	for left := w.random.IntN(w.rate); ; left-- {
		isLast := left <= 0 || at > 50
		if w.chance(8) {
			run := w.random.IntN(min(63-at, 13) + 1)
			if !isLast && at+run > 62 {
				run-- // There must be a place for the last coefficient.
			}
			escape(isLast, run)
			at += run + 1
		} else {
			first, count := 0, firstLast
			if isLast {
				first, count = firstLast, len(runs)-firstLast
			}
			i := first + w.random.IntN(count)
			if at+int(runs[i]) > 63 || !isLast && at+int(runs[i]) > 62 {
				i = first // This code has no zeros.
			}
			codes[i].Write(&w.Writer)
			w.noise(1)
			at += int(runs[i]) + 1
		}
		if isLast {
			return
		}
	}
}
