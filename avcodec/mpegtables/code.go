// Codes with a variable length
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

// Ported to Go from libavcodec/mpegvideodata.c in FFmpeg 9.1.

// Package mpegtables has the tables of MPEG-1, MPEG-2 and MPEG-4 video, and of the older formats that are similar: H.261, H.263,
// Flash video, MS MPEG-4 and WMV 7 and 8. The encoders and the decoders use them.
package mpegtables

import "github.com/avsuite-go/ffmpeg/internal/bitio"

// Code is a code with a variable length.
type Code struct {
	Bits   uint16
	Length uint8
}

// Write writes the code.
//
// Parameters:
//   - w: the output.
func (c *Code) Write(w *bitio.Writer) { w.Bits(int(c.Length), uint32(c.Bits)) }

// LongCode is a code with a variable length that can have more than 16 bits.
type LongCode struct {
	Bits   uint32
	Length uint8
}

// Write writes the code.
//
// Parameters:
//   - w: the output.
func (c *LongCode) Write(w *bitio.Writer) { w.Bits(int(c.Length), c.Bits) }

// List returns the codes for the decoder. The symbol of a code is its index. A code with the length zero does not exist.
//
// Parameters:
//   - codes: the codes. A package can use its own name for the type [Code].
func List[C ~struct {
	Bits   uint16
	Length uint8
}](codes []C) []bitio.Code {
	list := make([]bitio.Code, len(codes))
	for i, c := range codes {
		c := Code(c)
		list[i] = bitio.Code{Bits: uint32(c.Bits), Length: int(c.Length), Symbol: int32(i)}
	}
	return list
}

// ListLong is [List] for codes that can have more than 16 bits.
//
// Parameters: refer to List.
func ListLong[C ~struct {
	Bits   uint32
	Length uint8
}](codes []C) []bitio.Code {
	list := make([]bitio.Code, len(codes))
	for i, c := range codes {
		c := LongCode(c)
		list[i] = bitio.Code{Bits: c.Bits, Length: int(c.Length), Symbol: int32(i)}
	}
	return list
}

// LengthCode is a code for which only the length is known. The codes of a list are in ascending order.
type LengthCode struct {
	Symbol int8
	Length int8 // A negative length is for a code that has no meaning.
}

// ListLengths returns the codes for the decoder.
//
// Parameters:
//   - codes: the codes.
func ListLengths(codes []LengthCode) []bitio.Code {
	lengths, symbols := make([]int8, len(codes)), make([]int8, len(codes))
	for i, c := range codes {
		lengths[i], symbols[i] = c.Length, c.Symbol
	}
	return bitio.CodesFromLengths(lengths, symbols)
}
