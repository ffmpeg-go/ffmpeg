// Huffman codes of YLC and MidiVid Archive
// Copyright (c) 2019 Paul B Mahol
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

// Ported to Go from libavcodec/ylc.c and libavcodec/mvha.c in FFmpeg 9.1.

package capture

import (
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// branch is a node of a Huffman tree that is not a symbol.
type branch struct{ first, second int }

// newCodes makes a table from the number of times that each symbol occurs. The sequence of the nodes with the same number is
// different from that in [bitio.HuffmanCodes].
//
// Parameters:
//   - counts: the numbers. The function changes them. A symbol without a code has the number zero.
//   - symbols: the symbols, or nil if a symbol is the same as its index.
func newCodes(counts []uint32, symbols []byte) (*bitio.VLC, error) {
	const tableBits = 11
	leaves := len(counts)
	symbol := func(i int) int32 {
		if symbols != nil {
			return int32(symbols[i])
		}
		return int32(i)
	}
	var branches []branch
	for {
		// A new branch joins the nodes with the two smallest numbers.
		smallest, next := -1, -1
		value := func(i int) uint32 {
			if i < 0 {
				return math.MaxUint32
			}
			return counts[i]
		}
		for i, count := range counts {
			if count == 0 || count >= value(next) {
				continue
			}
			if count >= value(smallest) {
				next = i
			} else {
				smallest, next = i, smallest
			}
		}
		if next < 0 {
			break
		}
		a, b := counts[smallest], counts[next]
		if a >= math.MaxUint32-b {
			return nil, picture.Invalid("table")
		}
		counts[smallest], counts[next] = 0, 0
		counts = append(counts, a+b)
		branches = append(branches, branch{next, smallest})
	}
	if len(branches) == 0 {
		// FFmpeg uses the symbol after the last one if there is only one symbol.
		return bitio.NewVLC(1, []bitio.Code{{Bits: 1, Length: 1, Symbol: int32(byte(symbol(leaves-1) + 1))}})
	}
	var codes []bitio.Code
	var visit func(node int, bits uint32, length int)
	visit = func(node int, bits uint32, length int) {
		if node < leaves {
			codes = append(codes, bitio.Code{Bits: bits, Length: length, Symbol: symbol(node)})
			return
		}
		b := branches[node-leaves]
		visit(b.first, bits<<1|1, length+1)
		visit(b.second, bits<<1, length+1)
	}
	visit(len(counts)-1, 0, 0)
	return bitio.NewVLC(tableBits, codes)
}
