// Copyright (c) 2002-2014 Michael Niedermayer <michaelni@gmx.at>
// Copyright (c) 2011 Konstantin Shishkov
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

// Ported to Go from libavcodec/huffyuv.c, libavcodec/utvideodec.c and libavcodec/vlc.c in FFmpeg 9.1.

package losslessvideo

import (
	"encoding/binary"
	"errors"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// tableBits is the number of bits in an index of a table for codes.
const tableBits = 12

// errCodes shows that the lengths of the codes are not correct.
var errCodes = errors.New("lossless: the lengths of the Huffman codes are not correct")

// NewCodes makes a table from the lengths of the codes. The longest codes have the smallest values.
//
// Parameters:
//   - lengths: the number of bits for each symbol, from 0 to 32. Zero means that there is no code.
//   - descending: true if, for codes with the same length, the largest symbol has the smallest value.
func NewCodes(lengths []uint8, descending bool) (*bitio.VLC, error) {
	const longest = 32
	var starts [longest + 2]int // The position of the first symbol for each length.
	for _, n := range lengths {
		if n > longest {
			return nil, errCodes
		}
		if n > 0 {
			starts[n-1]++
		}
	}
	for n := longest - 1; n >= 0; n-- {
		starts[n] += starts[n+1]
	}
	codes := make([]bitio.Code, starts[0])
	for i := range lengths {
		symbol := i
		if descending {
			symbol = len(lengths) - 1 - i
		}
		if n := lengths[symbol]; n > 0 {
			codes[starts[n]] = bitio.Code{Length: int(n), Symbol: int32(symbol)}
			starts[n]++
		}
	}
	next := uint64(0) // The next code, with its first bit at bit 31.
	for i := range codes {
		c := &codes[i]
		step := uint64(1) << (longest - c.Length)
		if next&(step-1) != 0 || next+step > 1<<longest {
			return nil, errCodes
		}
		c.Bits = uint32(next >> (longest - c.Length))
		next += step
	}
	return bitio.NewVLC(tableBits, codes)
}

// group has the symbols of the codes that are complete in the bits of an index.
type group struct {
	symbols uint32 // The first symbol is in the lowest bits.
	count   uint8
	length  uint8 // The number of bits of all codes in the group.
}

// newGroups makes the groups for all indexes.
//
// Parameters:
//   - size: the number of bits of a symbol in a group.
//   - most: the largest number of symbols in a group.
//   - codes: the tables. The first symbol uses the first table, and so on. After the last table, the first one follows.
func newGroups(size, most int, codes ...*bitio.VLC) []group {
	const count = 1 << tableBits
	type code struct {
		symbol int32
		length uint8
	}
	firsts := make([][count]code, len(codes)) // The first code for each index.
	for i, table := range codes {
		for index := range firsts[i] {
			symbol, length := table.Find(uint64(index) << (64 - tableBits))
			if length > tableBits {
				length = 0
			}
			firsts[i][index] = code{symbol, uint8(length)}
		}
	}
	groups := make([]group, count)
	for index := range groups {
		g := &groups[index]
		for n := range most {
			c := firsts[n%len(codes)][index<<g.length&(count-1)]
			if c.length == 0 || g.length+c.length > tableBits {
				break
			}
			g.symbols |= uint32(c.symbol) & (1<<size - 1) << (n * size)
			g.length += c.length
			g.count++
		}
	}
	return groups
}

// Table decodes rows in which all samples use the same codes. It finds some samples with one access to memory.
type Table[T Sample] struct {
	Codes  *bitio.VLC
	groups []group
}

// NewTable makes a table.
//
// Parameters:
//   - codes: the codes from [NewCodes].
func NewTable[T Sample](codes *bitio.VLC) *Table[T] {
	const all = 32 // The number of bits for symbols in a group.
	size := bits.Len64(uint64(^T(0)))
	return &Table[T]{codes, newGroups(size, all/size, codes)}
}

// Read decodes the first samples of a row and returns their number. It stops near the end of the data and before a code
// that does not exist. The caller must decode the other samples one at a time.
//
// Parameters:
//   - r: the bitstream.
//   - row: gets the samples.
func (t *Table[T]) Read(r *bitio.Reader, row []T) int {
	const (
		enough  = 64 // More bits than two codes can have.
		lookups = 4  // The number of indexes in one window.
	)
	most := 32 / bits.Len64(uint64(^T(0)))
	x := 0
	for x < len(row) && r.Left() >= enough {
		window, used := r.Window(), 0
		if x+lookups*most <= len(row) {
			for range lookups {
				g := t.groups[window>>(64-tableBits)]
				putSymbols(row[x:], g.symbols)
				x += int(g.count)
				window <<= g.length
				used += int(g.length)
			}
			if used > 0 {
				r.Skip(used)
				continue
			}
		}
		symbol, length := t.Codes.Find(window)
		if length == 0 {
			break
		}
		row[x] = T(symbol)
		x++
		r.Skip(length)
	}
	return x
}

// ReadRow decodes a complete row. After the end of the data, it does not change the other samples. It returns false if a code
// does not exist.
//
// Parameters:
//   - r: the bitstream.
//   - row: gets the samples.
//   - margin: the number of samples at the end of the row for which FFmpeg ignores a code that does not exist.
func (t *Table[T]) ReadRow(r *bitio.Reader, row []T, margin int) bool {
	for x := t.Read(r, row); x < len(row) && r.Left() > 0; x++ {
		symbol, length := t.Codes.Find(r.Window())
		if length == 0 && x < len(row)-margin {
			return false
		}
		row[x] = T(symbol)
		r.Skip(length)
	}
	return true
}

// putSymbols writes the symbols of a group.
//
// Parameters:
//   - row: gets the symbols. There must be space for the largest number of symbols in a group.
//   - symbols: the symbols.
func putSymbols[T Sample](row []T, symbols uint32) {
	switch row := any(row).(type) {
	case []uint8:
		binary.LittleEndian.PutUint32(row, symbols)
	case []uint16:
		row[1] = uint16(symbols >> 16)
		row[0] = uint16(symbols)
	}
}

// Joint decodes small groups of samples in which each sample has its own codes.
type Joint struct {
	codes  []*bitio.VLC
	groups []group
}

// NewJoint makes a table.
//
// Parameters:
//   - codes: the codes for each sample of a group, at most four.
func NewJoint(codes ...*bitio.VLC) *Joint { return &Joint{codes, newGroups(8, len(codes), codes...)} }

// Read decodes one group. The first sample is in the lowest 8 bits.
//
// Parameters:
//   - r: the bitstream.
func (j *Joint) Read(r *bitio.Reader) uint32 {
	g := &j.groups[r.Window()>>(64-tableBits)]
	if int(g.count) == len(j.codes) {
		r.Skip(int(g.length))
		return g.symbols
	}
	return j.readEach(r)
}

// readEach decodes the samples of a group one at a time.
//
// Parameters:
//   - r: the bitstream.
func (j *Joint) readEach(r *bitio.Reader) (symbols uint32) {
	for i, codes := range j.codes {
		symbols |= uint32(uint8(r.VLC(codes))) << (8 * i)
	}
	return symbols
}

// SwapWords changes the order of the bytes in each group of four bytes. The bytes of an incomplete group at
// the end become zero.
//
// Parameters:
//   - buffer: the result of the last call, or nil. The function uses the memory again.
//   - src: the data.
func SwapWords(buffer, src []byte) []byte {
	const (
		pair = 8
		word = 4
	)
	buffer = append(buffer[:0], src...)
	complete := len(src) &^ (word - 1)
	clear(buffer[complete:])
	rest := buffer[:complete]
	for ; len(rest) >= pair; rest = rest[pair:] {
		v := bits.ReverseBytes64(binary.LittleEndian.Uint64(rest))
		binary.LittleEndian.PutUint64(rest, bits.RotateLeft64(v, 32))
	}
	if len(rest) >= word {
		binary.LittleEndian.PutUint32(rest, binary.BigEndian.Uint32(rest))
	}
	return buffer
}

// SwapPairs changes the order of the bytes in each group of two bytes. A last byte without a partner becomes zero. The parameters
// are the same as for [SwapWords].
func SwapPairs(buffer, src []byte) []byte {
	const (
		word = 8
		low  = 0x00ff00ff00ff00ff // The first byte of each pair.
	)
	buffer = append(buffer[:0], src...)
	complete := len(src) &^ 1
	clear(buffer[complete:])
	rest := buffer[:complete]
	for ; len(rest) >= word; rest = rest[word:] {
		v := binary.LittleEndian.Uint64(rest)
		binary.LittleEndian.PutUint64(rest, v>>8&low|v&low<<8)
	}
	for ; len(rest) >= 2; rest = rest[2:] {
		rest[0], rest[1] = rest[1], rest[0]
	}
	return buffer
}
