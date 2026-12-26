// Tables for the RealAudio Lossless decoder
// Copyright (c) 2012 Konstantin Shishkov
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

// Ported to Go from libavcodec/ralfdata.h in FFmpeg 9.1.

package ralf

import (
	_ "embed"
	"sync"

	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

const (
	tapScales = 10
	tapTables = 11
	longest   = 16 // The number of bits in the longest code.
)

// codeLengths contains the lengths of the codes of all tables. Each length has 4 bits. The value zero is the length 1.
//
//go:embed codes.bin
var codeLengths string

// table returns a table of codes. The first call makes the table, because most streams use only a small number of the tables.
type table func() *bitio.VLC

// tableSet contains the tables for a type of channel.
type tableSet struct {
	predictor table
	bias      table
	mode      table                       // Selects the table for the residual.
	taps      [tapScales][tapTables]table // The coefficients of the predictor.
	short     [15]table                   // Pairs of small residual values.
	long      [125]table                  // Pairs of large residual values.
}

// tables returns the tables for a channel, for a mean value of two channels and for a difference of two channels.
var tables = sync.OnceValue(func() *[3]tableSet {
	sets, position := new([3]tableSet), 0
	// add makes the next table. The tables have a fixed distance in the data.
	add := func(t *table, symbols, distance int) {
		lengths := codeLengths[position : position+distance]
		position += distance
		*t = sync.OnceValue(func() *bitio.VLC { return newTable(lengths, symbols) })
	}
	for i := range sets {
		add(&sets[i].predictor, 643, 324)
	}
	for i := range sets {
		add(&sets[i].bias, 255, 128)
	}
	for i := range sets {
		add(&sets[i].mode, 140, 72)
	}
	for i := range sets {
		for scale := range sets[i].taps {
			for j := range sets[i].taps[scale] {
				add(&sets[i].taps[scale][j], 43, 24)
			}
		}
	}
	for i := range sets {
		for j := range sets[i].short {
			add(&sets[i].short[j], 169, 88)
		}
	}
	for i := range sets {
		for j := range sets[i].long {
			add(&sets[i].long[j], 441, 224)
		}
	}
	return sets
})

// newTable makes a table. Short codes come first, and codes of the same length are in the order of the symbols.
//
// Parameters:
//   - packed: a part of the string codeLengths.
//   - symbols: the number of symbols.
func newTable(packed string, symbols int) *bitio.VLC {
	order, lengths := make([]int16, 0, symbols), make([]int8, 0, symbols)
	for length := 1; length <= longest; length++ {
		for i := range symbols {
			if int(packed[i/2]>>(4-i%2*4)&15)+1 == length {
				order, lengths = append(order, int16(i)), append(lengths, int8(length))
			}
		}
	}
	return bitio.MustVLC(9, bitio.CodesFromLengths(lengths, order))
}
