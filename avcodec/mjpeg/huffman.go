// MJPEG encoder
// Copyright (c) 2000, 2001 Fabrice Bellard
// Copyright (c) 2003 Alex Beregszaszi
// Copyright (c) 2003-2004 Michael Niedermayer
// Copyright (c) 2016 William Ma, Ted Ying, Jerry Jiang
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

// Ported to Go from libavcodec/mjpegenc_common.c, libavcodec/mjpegenc_huffman.c, and libavcodec/jpegtabs.h in FFmpeg 9.1.

package mjpeg

import (
	"bytes"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/internal/avsort"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// maxCodeLength is the length of the longest Huffman code in bits.
const maxCodeLength = 16

// Codes is a Huffman table for an encoder.
type Codes struct {
	Lengths [256]uint8  // The length of the code for each symbol, or zero if the symbol has no code.
	bits    [256]uint16 // The code for each symbol.
	counts  [maxCodeLength + 1]uint8
	symbols []uint8 // The symbols in the order of their codes.
}

// newCodes makes the codes of a table.
//
// Parameters:
//   - counts: the number of codes for each length.
//   - symbols: the symbols in the order of their codes.
func newCodes(counts [maxCodeLength + 1]uint8, symbols []uint8) *Codes {
	c := &Codes{counts: counts, symbols: symbols}
	code := uint16(0)
	for length := 1; length <= maxCodeLength; length++ {
		for range counts[length] {
			c.Lengths[symbols[0]], c.bits[symbols[0]] = uint8(length), code
			symbols = symbols[1:]
			code++
		}
		code <<= 1
	}
	return c
}

// append adds the table to a header.
//
// Parameters:
//   - data: the header.
//   - selector: the type and the number of the table.
func (c *Codes) append(data []byte, selector byte) []byte {
	data = append(data, selector)
	data = append(data, c.counts[1:]...)
	return append(data, c.symbols...)
}

// Coefficient is a symbol of a Huffman table and the value after it.
type Coefficient struct {
	Symbol uint8 // The number of zeros before the value, multiplied by 16, plus the number of bits of the value.
	Value  int16 // A negative value is one less than the number that it represents.
}

// NewCoefficient makes the symbol for a number.
//
// Parameters:
//   - run: the number of zeros before the number, from 0 to 15.
//   - value: the number.
func NewCoefficient(run, value int) Coefficient {
	size := bits.Len(uint(max(value, -value)))
	return Coefficient{Symbol: uint8(run<<4 | size), Value: int16(value + value>>63)}
}

// Write writes a symbol and its value.
//
// Parameters:
//   - w: the output.
//   - v: the symbol and the value.
func (c *Codes) Write(w *bitio.Writer, v Coefficient) {
	size := uint(v.Symbol & 15)
	w.Bits(int(c.Lengths[v.Symbol])+int(size), uint32(c.bits[v.Symbol])<<size|uint32(v.Value)&(1<<size-1))
}

// Tables has the Huffman tables of a picture. The first element is for the luma, and the second element is for the chroma.
type Tables struct {
	Means   [2]*Codes // For the differences of the mean values.
	Details [2]*Codes // For the other coefficients.
}

// Usual has the tables of the JPEG standard, section K.3.
var Usual = Tables{
	Means: [2]*Codes{
		newCodes([17]uint8{0, 0, 1, 5, 1, 1, 1, 1, 1, 1, 0, 0, 0, 0, 0, 0, 0}, usualSizes),
		newCodes([17]uint8{0, 0, 3, 1, 1, 1, 1, 1, 1, 1, 1, 1, 0, 0, 0, 0, 0}, usualSizes),
	},
	Details: [2]*Codes{
		newCodes([17]uint8{0, 0, 2, 1, 3, 3, 2, 4, 3, 5, 5, 4, 4, 0, 0, 1, 125}, []uint8{
			0x01, 0x02, 0x03, 0x00, 0x04, 0x11, 0x05, 0x12, 0x21, 0x31, 0x41, 0x06, 0x13, 0x51, 0x61, 0x07, 0x22, 0x71, 0x14, 0x32,
			0x81, 0x91, 0xA1, 0x08, 0x23, 0x42, 0xB1, 0xC1, 0x15, 0x52, 0xD1, 0xF0, 0x24, 0x33, 0x62, 0x72, 0x82, 0x09, 0x0A, 0x16,
			0x17, 0x18, 0x19, 0x1A, 0x25, 0x26, 0x27, 0x28, 0x29, 0x2A, 0x34, 0x35, 0x36, 0x37, 0x38, 0x39, 0x3A, 0x43, 0x44, 0x45,
			0x46, 0x47, 0x48, 0x49, 0x4A, 0x53, 0x54, 0x55, 0x56, 0x57, 0x58, 0x59, 0x5A, 0x63, 0x64, 0x65, 0x66, 0x67, 0x68, 0x69,
			0x6A, 0x73, 0x74, 0x75, 0x76, 0x77, 0x78, 0x79, 0x7A, 0x83, 0x84, 0x85, 0x86, 0x87, 0x88, 0x89, 0x8A, 0x92, 0x93, 0x94,
			0x95, 0x96, 0x97, 0x98, 0x99, 0x9A, 0xA2, 0xA3, 0xA4, 0xA5, 0xA6, 0xA7, 0xA8, 0xA9, 0xAA, 0xB2, 0xB3, 0xB4, 0xB5, 0xB6,
			0xB7, 0xB8, 0xB9, 0xBA, 0xC2, 0xC3, 0xC4, 0xC5, 0xC6, 0xC7, 0xC8, 0xC9, 0xCA, 0xD2, 0xD3, 0xD4, 0xD5, 0xD6, 0xD7, 0xD8,
			0xD9, 0xDA, 0xE1, 0xE2, 0xE3, 0xE4, 0xE5, 0xE6, 0xE7, 0xE8, 0xE9, 0xEA, 0xF1, 0xF2, 0xF3, 0xF4, 0xF5, 0xF6, 0xF7, 0xF8,
			0xF9, 0xFA,
		}),
		newCodes([17]uint8{0, 0, 2, 1, 2, 4, 4, 3, 4, 7, 5, 4, 4, 0, 1, 2, 119}, []uint8{
			0x00, 0x01, 0x02, 0x03, 0x11, 0x04, 0x05, 0x21, 0x31, 0x06, 0x12, 0x41, 0x51, 0x07, 0x61, 0x71, 0x13, 0x22, 0x32, 0x81,
			0x08, 0x14, 0x42, 0x91, 0xA1, 0xB1, 0xC1, 0x09, 0x23, 0x33, 0x52, 0xF0, 0x15, 0x62, 0x72, 0xD1, 0x0A, 0x16, 0x24, 0x34,
			0xE1, 0x25, 0xF1, 0x17, 0x18, 0x19, 0x1A, 0x26, 0x27, 0x28, 0x29, 0x2A, 0x35, 0x36, 0x37, 0x38, 0x39, 0x3A, 0x43, 0x44,
			0x45, 0x46, 0x47, 0x48, 0x49, 0x4A, 0x53, 0x54, 0x55, 0x56, 0x57, 0x58, 0x59, 0x5A, 0x63, 0x64, 0x65, 0x66, 0x67, 0x68,
			0x69, 0x6A, 0x73, 0x74, 0x75, 0x76, 0x77, 0x78, 0x79, 0x7A, 0x82, 0x83, 0x84, 0x85, 0x86, 0x87, 0x88, 0x89, 0x8A, 0x92,
			0x93, 0x94, 0x95, 0x96, 0x97, 0x98, 0x99, 0x9A, 0xA2, 0xA3, 0xA4, 0xA5, 0xA6, 0xA7, 0xA8, 0xA9, 0xAA, 0xB2, 0xB3, 0xB4,
			0xB5, 0xB6, 0xB7, 0xB8, 0xB9, 0xBA, 0xC2, 0xC3, 0xC4, 0xC5, 0xC6, 0xC7, 0xC8, 0xC9, 0xCA, 0xD2, 0xD3, 0xD4, 0xD5, 0xD6,
			0xD7, 0xD8, 0xD9, 0xDA, 0xE2, 0xE3, 0xE4, 0xE5, 0xE6, 0xE7, 0xE8, 0xE9, 0xEA, 0xF2, 0xF3, 0xF4, 0xF5, 0xF6, 0xF7, 0xF8,
			0xF9, 0xFA,
		}),
	},
}

// usualSizes has the symbols of the usual tables for the mean values.
var usualSizes = []uint8{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11}

// weighted is a symbol, or a group of symbols, with the number of times that the picture has it.
type weighted struct {
	symbols []uint16
	count   int
}

// NewCodes makes the shortest codes for the symbols of a picture. It uses the package-merge algorithm.
//
// Parameters:
//   - counts: the number of times that the picture has each symbol.
func NewCodes(counts *[256]int) *Codes {
	// The additional symbol 256 gets the code that has only ones. JPEG does not permit this code.
	symbols := make([]weighted, 0, len(counts)+1)
	for i, count := range counts {
		if count != 0 {
			symbols = append(symbols, weighted{[]uint16{uint16(i)}, count})
		}
	}
	symbols = append(symbols, weighted{symbols: []uint16{256}})
	avsort.Quick(symbols, func(a, b weighted) int { return a.count - b.count })

	// Each step makes pairs from the last list and puts the symbols between them.
	list := symbols
	for range maxCodeLength - 1 {
		list = mergePairs(symbols, list)
	}
	list = mergePairs(nil, list)

	// The length of a code is the number of times that its symbol is in the first groups.
	var lengths [257]uint8
	for _, group := range list[:min(len(symbols)-1, len(list))] {
		for _, symbol := range group.symbols {
			lengths[symbol]++
		}
	}
	var lengthCounts [maxCodeLength + 1]uint8
	for _, length := range lengths[:256] {
		if length != 0 {
			lengthCounts[length]++
		}
	}
	sorted := make([]uint8, 0, len(symbols)-1)
	for i := len(symbols) - 1; i > 0; i-- {
		sorted = append(sorted, uint8(symbols[i].symbols[0]))
	}
	return newCodes(lengthCounts, sorted)
}

// mergePairs combines each two elements of a list, and merges the result with the symbols.
//
// Parameters:
//   - symbols: the symbols in the order of their counts.
//   - list: the list in the order of the counts. The function ignores the last element if their number is odd.
func mergePairs(symbols, list []weighted) []weighted {
	result := make([]weighted, 0, len(symbols)+len(list)/2)
	for len(symbols) > 0 || len(list) > 1 {
		if len(symbols) > 0 && (len(list) < 2 || symbols[0].count < list[0].count+list[1].count) {
			result = append(result, symbols[0])
			symbols = symbols[1:]
			continue
		}
		a, b := list[0], list[1]
		group := append(append(make([]uint16, 0, len(a.symbols)+len(b.symbols)), a.symbols...), b.symbols...)
		result = append(result, weighted{group, a.count + b.count})
		list = list[2:]
	}
	return result
}

// AppendEscaped fills the last byte of the coded pixels with ones and writes them. It puts a zero after each byte 0xFF.
//
// Parameters:
//   - w: the output. Its position must be the start of a byte.
//   - source: the coded pixels.
//   - skip: the number of bytes at the start that the function does not change. It can be negative.
func AppendEscaped(w, source *bitio.Writer, skip int) {
	source.Bits(-source.Len()&7, 0xFF)
	data := source.Bytes()
	if skip > 0 {
		skip = min(skip, len(data))
		w.Append(data[:skip])
		data = data[skip:]
	}
	for {
		end := bytes.IndexByte(data, 0xFF)
		if end < 0 {
			w.Append(data)
			return
		}
		w.Append(data[:end+1])
		w.Bits(8, 0)
		data = data[end+1:]
	}
}
