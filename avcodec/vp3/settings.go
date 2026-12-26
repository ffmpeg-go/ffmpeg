// Tables in the headers of Theora
// Copyright (C) 2003-2004 The FFmpeg project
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

// Ported to Go from libavcodec/vp3.c in FFmpeg 9.1.

package vp3

import (
	"math/bits"
	"sync"

	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// tokenTables is the number of sets of codes for the tokens: 16 for each group of coefficients.
const tokenTables = 5 * 16

// quantizerRange divides the quantizers into parts. The matrix for a quantizer is between the matrices at both ends of its part.
type quantizerRange struct {
	sizes    []int // The number of quantizers in each part. The sum is 63.
	matrices []int // The indexes of the matrices.
}

// settings has the tables that all frames of a stream use. In a VP3 or VP4 stream they are always the same.
type settings struct {
	firstScales [2]*[64]uint16 // The factors in percent of the first coefficient, for luma and chroma. The index is the quantizer.
	otherScales *[64]uint16    // The factors for the other coefficients.
	matrices    [][64]uint8
	ranges      [2][3]quantizerRange // The indexes are the use of a reference, and the plane.
	limits      *[64]uint8           // The limits of the edge filter.
	codes       *[tokenTables]*bitio.VLC
}

// settings3 returns the settings of VP3.
func settings3() settings {
	luma, chroma, reference := quantizerRange{[]int{63}, []int{0, 0}}, quantizerRange{[]int{63}, []int{1, 1}}, quantizerRange{[]int{63}, []int{2, 2}}
	return settings{
		firstScales: [2]*[64]uint16{&firstScales, &firstScales}, otherScales: &otherScales, limits: &filterLimits,
		matrices: [][64]uint8{matrixLuma, matrixChroma, matrixReference},
		ranges:   [2][3]quantizerRange{{luma, chroma, chroma}, {reference, reference, reference}},
		codes:    tokenTables3(),
	}
}

// settings4 returns the settings of VP4.
func settings4() settings {
	all := quantizerRange{[]int{63}, []int{0, 0}}
	return settings{
		firstScales: [2]*[64]uint16{&firstLumaScales4, &firstChromaScales4}, otherScales: &otherScales4, limits: &filterLimits4,
		matrices: [][64]uint8{matrix4},
		ranges:   [2][3]quantizerRange{{all, all, all}, {all, all, all}},
		codes:    tokenTables4(),
	}
}

// These functions return the tables for the tokens of VP3 and VP4. All decoders use the same tables.
var (
	tokenTables3 = sync.OnceValue(func() *[tokenTables]*bitio.VLC { return newTokenTables(&tokenCodes) })
	tokenTables4 = sync.OnceValue(func() *[tokenTables]*bitio.VLC { return newTokenTables(&tokenCodes4) })
)

// newTokenTables makes the tables for the tokens.
//
// Parameters:
//   - codes: the tokens and the lengths of their codes.
func newTokenTables(codes *[tokenTables][32][2]uint8) *[tokenTables]*bitio.VLC {
	tables := new([tokenTables]*bitio.VLC)
	for i := range tables {
		tables[i] = newTable(tokenBits, codesOf(codes[i][:]))
	}
	return tables
}

// calculate makes the factors for the coefficients of the blocks in a plane.
//
// Parameters:
//   - factors: gets the factors.
//   - quantizer: the index of the scale.
//   - hasReference: 1 for blocks with a reference, and 0 for others.
//   - plane: the number of the plane.
//   - version: the version of the format.
func (s *settings) calculate(factors *[64]int16, quantizer, hasReference, plane, version int) {
	parts := &s.ranges[hasReference][plane]
	part, end := 0, parts.sizes[0]
	for quantizer > end {
		part++
		end += parts.sizes[part]
	}
	size := parts.sizes[part]
	start := end - size
	first, last := &s.matrices[parts.matrices[part]], &s.matrices[parts.matrices[part+1]]
	offset := 3 * (1 + hasReference)
	for i := range factors {
		v := (2*(end-quantizer)*int(first[i]) + 2*(quantizer-start)*int(last[i]) + size) / (2 * size)
		scale, least := int(s.otherScales[quantizer]), 8<<hasReference
		if i == 0 {
			scale, least = int(s.firstScales[min(plane, 1)][quantizer]), 16<<hasReference
		}
		if i == 0 || version < firstVP4 {
			v = min(max(scale*v/100*4, least), 4096)
		} else {
			v = (scale*(v-offset)/100 + offset) * 4
		}
		factors[i] = int16(v)
	}
}

// readTheoraSettings reads the third header of a Theora stream.
//
// Parameters:
//   - header: the header.
//   - version: the version of Theora.
func readTheoraSettings(header []byte, version int) (s settings, err error) {
	r := bitio.NewReader(header)
	r.Skip(8 * len("Xtheora"))
	s = settings{limits: &filterLimits, otherScales: new([64]uint16)}
	width, count := 16, 3 // The number of bits in a scale, and the number of matrices.
	if version >= alpha3 {
		n := int(r.Bits(3))
		s.limits = new([64]uint8)
		for i := range s.limits {
			s.limits[i] = uint8(r.Bits(n))
		}
		width = int(r.Bits(4)) + 1
	}
	for i := range s.otherScales {
		s.otherScales[i] = uint16(r.Bits(width))
	}
	if version >= alpha3 {
		width = int(r.Bits(4)) + 1
	}
	scales := new([64]uint16)
	for i := range scales {
		scales[i] = uint16(r.Bits(width))
	}
	s.firstScales = [2]*[64]uint16{scales, scales}
	if version >= alpha3 {
		count = int(r.Bits(9)) + 1
	}
	if count > 384 {
		return s, picture.Invalid("number of matrices")
	}
	s.matrices = make([][64]uint8, count)
	for i := range s.matrices {
		for j := range s.matrices[i] {
			s.matrices[i][j] = uint8(r.Bits(8))
		}
	}
	if err := s.readRanges(&r); err != nil {
		return s, err
	}
	s.codes = new([tokenTables]*bitio.VLC)
	for i := range s.codes {
		codes, err := readTree(&r, nil, 0, 0)
		if err != nil {
			return s, err
		}
		if s.codes[i], err = bitio.NewVLC(tokenBits, codes); err != nil {
			return s, err
		}
	}
	return s, nil
}

// readRanges reads the parts of the quantizers.
//
// Parameters:
//   - r: the header.
func (s *settings) readRanges(r *bitio.Reader) error {
	// These are in the sequence of the header. Thus the index minus 3 is the same plane without a reference.
	var ranges [6]quantizerRange
	for i := range ranges {
		if i > 0 && !r.Flag() {
			from := i - 1
			if i >= 3 && r.Flag() {
				from = i - 3
			}
			ranges[i] = ranges[from]
			continue
		}
		for quantizer := 0; ; {
			matrix := int(r.Bits(max(bits.Len(uint(len(s.matrices)-1)), 1)))
			if matrix >= len(s.matrices) {
				return picture.Invalid("number of a matrix")
			}
			ranges[i].matrices = append(ranges[i].matrices, matrix)
			if quantizer >= 63 {
				if quantizer > 63 {
					return picture.Invalid("number of quantizers")
				}
				break
			}
			size := int(r.Bits(bits.Len(uint(63-quantizer)))) + 1
			ranges[i].sizes = append(ranges[i].sizes, size)
			quantizer += size
		}
	}
	s.ranges = [2][3]quantizerRange{[3]quantizerRange(ranges[:3]), [3]quantizerRange(ranges[3:])}
	return nil
}

// readTree reads a part of the tree with the codes for the tokens. It returns the list with the new codes.
//
// Parameters:
//   - r: the header.
//   - codes: the codes before this part.
//   - code, length: the bits from the root of the tree to this part, and their number.
func readTree(r *bitio.Reader, codes []bitio.Code, code uint32, length int) ([]bitio.Code, error) {
	if r.Flag() {
		if len(codes) >= 32 {
			return nil, picture.Invalid("number of codes")
		}
		token := int32(r.Bits(5))
		if length == 0 {
			return codes, nil // FFmpeg also ignores a code without bits.
		}
		return append(codes, bitio.Code{Bits: code, Length: length, Symbol: token}), nil
	}
	if length >= 31 {
		return nil, picture.Invalid("length of a code")
	}
	codes, err := readTree(r, codes, code<<1, length+1)
	if err != nil {
		return nil, err
	}
	return readTree(r, codes, code<<1|1, length+1)
}
