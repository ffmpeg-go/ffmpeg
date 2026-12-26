// Copyright (C) 2004 Gildas Bazin, 2007 Konstantin Shishkov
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

// Ported to Go from libavcodec/dcahuff.c in FFmpeg 9.1.

package dca

import (
	"math/bits"
	"sync"

	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// coreBooks contains the codebooks of the core.
type coreBooks struct {
	samples      [10][7]*bitio.VLC // The first index is the quantizer less 1.
	allocation   [5]*bitio.VLC
	scaleFactors [5]*bitio.VLC
	transitions  [4]*bitio.VLC
}

// books returns the codebooks of the core.
var books = sync.OnceValue(func() *coreBooks {
	b := new(coreBooks)
	lists := quantizerCodes[:]
	for i := range b.samples {
		for j := range selectorBooks[i] {
			b.samples[i][j] = newBook(lists[0], -int32(len(lists[0])/2), bitio.NewVLC)
			lists = lists[1:]
		}
	}
	fillBooks(b.allocation[:], allocationCodes[:], 1, bitio.NewVLC)
	fillBooks(b.scaleFactors[:], scaleFactorCodes[:], -64, bitio.NewVLC)
	fillBooks(b.transitions[:], transitionCodes[:], 0, bitio.NewVLC)
	return b
})

// expressBooks contains the codebooks of DTS Express.
type expressBooks struct {
	toneGroups                                             [5]*bitio.VLC
	toneScale, damping, phase, firstAmplitude, approximate *bitio.VLC
	amplitude, average, stereo, grid2, grid3, residual     *bitio.VLC
}

// littleBooks returns the codebooks of DTS Express.
var littleBooks = sync.OnceValue(func() *expressBooks {
	b := new(expressBooks)
	fillBooks(b.toneGroups[:], toneGroupCodes[:], -1, newLittleVLC)
	for _, l := range []struct {
		book  **bitio.VLC
		codes []code
	}{
		{&b.toneScale, toneScaleCodes[:]}, {&b.damping, dampingCodes[:]}, {&b.phase, phaseCodes[:]},
		{&b.firstAmplitude, firstAmplitudeCodes[:]}, {&b.approximate, approximateCodes[:]}, {&b.amplitude, amplitudeCodes[:]},
		{&b.average, averageCodes[:]}, {&b.stereo, stereoCodes[:]}, {&b.grid2, grid2Codes[:]}, {&b.grid3, grid3Codes[:]},
	} {
		*l.book = newBook(l.codes, -1, newLittleVLC)
	}
	b.residual = newBook(residualCodes[:], 0, newLittleVLC)
	return b
})

// newLittleVLC makes a table for a little-endian stream.
//
// Parameters:
//   - size: the number of bits in an index of the first level.
//   - codes: the codes. The first bit is the highest one.
func newLittleVLC(size int, codes []bitio.Code) (*bitio.VLC, error) {
	for i, c := range codes {
		codes[i].Bits = bits.Reverse32(c.Bits) >> (32 - c.Length)
	}
	return bitio.NewLittleVLC(size, codes)
}

// fillBooks makes a table from each list of codes.
//
// Parameters:
//   - dst: the tables.
//   - lists: the lists.
//   - offset, newVLC: refer to newBook.
func fillBooks(dst []*bitio.VLC, lists [][]code, offset int32, newVLC func(int, []bitio.Code) (*bitio.VLC, error)) {
	for i := range dst {
		dst[i] = newBook(lists[i], offset, newVLC)
	}
}

// newBook makes a table from a list of codes.
//
// Parameters:
//   - list: the codes in ascending order.
//   - offset: the number to add to each symbol.
//   - newVLC: the function that makes the table for the order of the bits.
func newBook(list []code, offset int32, newVLC func(int, []bitio.Code) (*bitio.VLC, error)) *bitio.VLC {
	const tableBits = 9
	codes, longest := expand(list, offset)
	book, err := newVLC(min(longest, tableBits), codes)
	if err != nil {
		panic(err) // The lists are constant.
	}
	return book
}

// expand calculates the bits of the codes in a list.
//
// Parameters:
//   - list: the codes in ascending order.
//   - offset: the number to add to each symbol.
//
// The other result is the length of the longest code.
func expand(list []code, offset int32) ([]bitio.Code, int) {
	codes := make([]bitio.Code, len(list))
	next, longest := uint32(0), 0 // The first bit of the next code is the highest bit of the number.
	for i, c := range list {
		codes[i] = bitio.Code{Bits: next >> (32 - c.length), Length: int(c.length), Symbol: int32(c.symbol) + offset}
		next += 1 << (32 - c.length)
		longest = max(longest, int(c.length))
	}
	return codes, longest
}
