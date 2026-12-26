// Codes for Indeo Video Interactive 4 and 5
// Copyright (c) 2009 Maxim Poliakovski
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

// Ported to Go from libavcodec/ivi.c in FFmpeg 9.1.

package indeo

import (
	_ "embed"
	"slices"
	"sync"

	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

const (
	longestCode = 13
	// mostSymbols is the number of symbols that a table can have.
	mostSymbols = 256
	// customTable is the number of a table that is in the stream. A lower number is one of the default tables, and this number
	// is also the default table if the stream has no number.
	customTable = 7
)

// The default tables. Refer to [newCodes] for the numbers.
var (
	macroblockRows = [8][]uint8{
		{0, 4, 5, 4, 4, 4, 6, 6},
		{0, 2, 2, 3, 3, 3, 3, 5, 3, 2, 2, 2},
		{0, 2, 3, 4, 3, 3, 3, 3, 4, 3, 2, 2},
		{0, 3, 4, 4, 3, 3, 3, 3, 3, 2, 2, 2},
		{0, 4, 4, 3, 3, 3, 3, 2, 3, 3, 2, 1, 1},
		{0, 4, 4, 4, 4, 3, 3, 3, 2},
		{0, 4, 4, 4, 4, 3, 3, 2, 2, 2},
		{0, 4, 4, 4, 3, 3, 2, 3, 2, 2, 2, 2},
	}
	blockRows = [8][]uint8{
		{1, 2, 3, 4, 4, 7, 5, 5, 4, 1},
		{2, 3, 4, 4, 4, 7, 5, 4, 3, 3, 2},
		{2, 4, 5, 5, 5, 5, 6, 4, 4, 3, 1, 1},
		{3, 3, 4, 4, 5, 6, 6, 4, 4, 3, 2, 1, 1},
		{3, 4, 4, 5, 5, 5, 6, 5, 4, 2, 2},
		{3, 4, 5, 5, 5, 5, 6, 4, 3, 3, 2, 1, 1},
		{3, 4, 5, 5, 5, 6, 5, 4, 3, 3, 2, 1, 1},
		{3, 4, 4, 5, 5, 5, 6, 5, 5},
	}
)

// defaultCodes has the default tables for the information of the macroblocks and for the blocks.
var defaultCodes = sync.OnceValue(func() *struct{ macroblocks, blocks [8]*bitio.VLC } {
	tables := new(struct{ macroblocks, blocks [8]*bitio.VLC })
	for i := range macroblockRows {
		tables.macroblocks[i], _ = newCodes(macroblockRows[i])
		tables.blocks[i], _ = newCodes(blockRows[i])
	}
	return tables
})

// newCodes makes a table with codes.
//
// Parameters:
//   - rows: the codes in row i start with i bits that are one, and a zero if this is not the last row. Each item is the number of
//     bits after them.
func newCodes(rows []uint8) (*bitio.VLC, error) {
	var codes []bitio.Code
	for i, extra := range rows {
		length, prefix := i+int(extra), uint32(1<<i-1)
		if i < len(rows)-1 {
			length++
			prefix <<= 1
		}
		if length > longestCode && len(codes) < mostSymbols {
			return nil, picture.Invalid("length of a code")
		}
		for j := uint32(0); j < 1<<extra && len(codes) < mostSymbols; j++ {
			codes = append(codes, bitio.Code{Bits: prefix<<extra | j, Length: max(length, 1), Symbol: int32(len(codes))})
		}
	}
	return bitio.NewSwappedVLC(longestCode, codes)
}

// codeTable has the current codes of a part of the stream.
type codeTable struct {
	*bitio.VLC
	defaults *[8]*bitio.VLC
	rows     []uint8 // The last table from the stream.
	custom   *bitio.VLC
}

// read reads the number of a table, or a full table.
//
// Parameters:
//   - r: the bits.
//   - isPresent: false if the stream has no number.
func (t *codeTable) read(r *bitio.LittleReader, isPresent bool) (err error) {
	number := customTable
	if isPresent {
		number = int(r.Bits(3))
	}
	if !isPresent || number != customTable {
		t.VLC = t.defaults[number]
		return nil
	}
	rows := make([]uint8, r.Bits(4))
	if len(rows) == 0 {
		return picture.Invalid("table of codes")
	}
	for i := range rows {
		rows[i] = uint8(r.Bits(4))
	}
	if t.custom == nil || !slices.Equal(rows, t.rows) {
		if t.custom, err = newCodes(rows); err != nil {
			t.custom = nil
			return err
		}
		t.rows = rows
	}
	t.VLC = t.custom
	return nil
}

// signed changes a number without a sign to a number with a sign. The lowest bit is the sign.
//
// Parameters:
//   - v: the number.
func signed(v int32) int32 { return -(v>>1 ^ -(v & 1)) }

// runMap has the meaning of the symbols in a block.
type runMap struct {
	end, escape uint8
	runs        [mostSymbols]uint8
	values      [mostSymbols]int8
}

// runData has the two special symbols, the runs and the values for each default map.
//
//go:embed runs.bin
var runData []byte

// defaultRuns has the default maps.
var defaultRuns = sync.OnceValue(func() *[9]runMap {
	maps := new([9]runMap)
	b := bitio.NewBytes(runData)
	for i := range maps {
		m := &maps[i]
		m.end, m.escape = b.Byte(), b.Byte()
		b.Read(m.runs[:])
		for j := range m.values {
			m.values[j] = int8(b.Byte())
		}
	}
	return maps
})

// swap changes the meanings of two symbols with each other.
//
// Parameters:
//   - a, b: the symbols.
func (m *runMap) swap(a, b uint8) {
	m.runs[a], m.runs[b] = m.runs[b], m.runs[a]
	m.values[a], m.values[b] = m.values[b], m.values[a]
	for _, symbol := range [2]*uint8{&m.end, &m.escape} {
		if *symbol == a || *symbol == b {
			*symbol ^= a ^ b
		}
	}
}
