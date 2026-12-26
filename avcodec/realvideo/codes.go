// Codes for the coefficients of RealVideo 3, 4 and 6
// Copyright (c) 2007 Mike Melanson, Konstantin Shishkov
// Copyright (C) 2023 Peter Ross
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

// Ported to Go from libavcodec/rv34.c and libavcodec/rv60dec.c in FFmpeg 9.1.

// Package realvideo has the codes of the coefficients that RealVideo 3, 4 and 6 use.
package realvideo

import "github.com/avsuite-go/ffmpeg/internal/bitio"

// Lengths makes codes from a list of lengths.
type Lengths struct{ Data []byte }

// Next makes the next table. The codes are in the sequence of their lengths. Codes with the same length are in the sequence of the
// symbols. A length of zero means that there is no code.
//
// Parameters:
//   - size: the number of symbols.
//   - symbol: returns the meaning for an index.
func (l *Lengths) Next(size int, symbol func(i int) int) *bitio.VLC {
	const longest = 16
	var counts, codes [longest + 1]uint32
	list := l.Data[:size]
	l.Data = l.Data[size:]
	for _, length := range list {
		counts[length]++
	}
	counts[0] = 0
	for i := 1; i <= longest; i++ {
		codes[i] = (codes[i-1] + counts[i-1]) << 1
	}
	result := make([]bitio.Code, 0, size)
	for i, length := range list {
		result = append(result, bitio.Code{Bits: codes[length], Length: int(length), Symbol: int32(symbol(i))})
		codes[length]++
	}
	return bitio.MustVLC(9, result)
}

// These are the numbers of the symbols of the tables.
const (
	levelCount     = 4 * 3 * 3 * 3
	remainingCount = 32
)

// Levels returns the levels of four coefficients. Each has 2 bits.
//
// Parameters:
//   - i: a number with base 3. The first digit can be 3.
func Levels(i int) int { return i/27<<6 | i/9%3<<4 | i/3%3<<2 | i%3 }

// Firsts makes the next table with the levels of the first 2x2 coefficients in a block. The three lowest bits of a symbol tell which
// of the other groups have coefficients.
func (l *Lengths) Firsts() *bitio.VLC {
	return l.Next(levelCount<<3, func(i int) int { return Levels(i>>3)<<3 | i&7 })
}

// Groups makes the next two tables with the levels of 2x2 coefficients, for the luma and the chroma.
func (l *Lengths) Groups() [2]*bitio.VLC {
	return [2]*bitio.VLC{l.Next(levelCount, Levels), l.Next(levelCount, Levels)}
}

// Remaining makes the next table with the remaining parts of large levels.
func (l *Lengths) Remaining() *bitio.VLC {
	return l.Next(remainingCount, func(i int) int { return i })
}

// Codes has the codes for the coefficients of blocks with 4x4 coefficients.
type Codes struct {
	Firsts    [4]*bitio.VLC // The levels of the first 2x2 coefficients in a block.
	Middles   [2]*bitio.VLC // The levels of the 2x2 coefficients to the right and below. The second table is for the chroma.
	Lasts     [2]*bitio.VLC // The levels of the last 2x2 coefficients.
	Remaining *bitio.VLC    // The remaining part of a large level.
}

// InterSets has the number of the set of codes for each quantizer of a block with motion.
var InterSets = [32]uint8{
	0, 0, 0, 0, 0, 0, 0, 1, 1, 1, 1, 2, 2, 2, 2, 3, 3, 3, 3, 4, 4, 4, 4, 5, 5, 5, 5, 6, 6, 6, 6, 6,
}

// IntraSets has the number of the set of codes for each quantizer of a block without motion.
var IntraSets = [32]uint8{
	0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1, 1, 1, 1, 1, 1, 2, 2, 2, 2, 3, 3, 3, 3, 3, 4, 4, 4, 4, 4, 0, 0,
}

// Scales has the factor for the coefficients of each quantizer.
var Scales = [32]int32{
	60, 67, 76, 85, 96, 108, 121, 136, 152, 171, 192, 216, 242, 272, 305, 341,
	383, 432, 481, 544, 606, 683, 767, 854, 963, 1074, 1212, 1392, 1566, 1708, 1978, 2211,
}

// chromaQuantizers has the quantizers of the chroma for each quantizer of the luma. The second list is for the first coefficient.
var chromaQuantizers = [2][32]uint8{
	{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 17, 18, 19, 20, 20, 21, 22, 22, 23, 23, 24, 24, 25, 25},
	{0, 0, 0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 15, 16, 17, 18, 18, 19, 20, 20, 21, 21, 22, 22, 23, 23},
}

// ChromaScales returns the factors for the first coefficient of the chroma and for the other ones.
//
// Parameters:
//   - quantizer: the quantizer of the luma.
func ChromaScales(quantizer int) (mean, other int32) {
	return Scales[chromaQuantizers[1][quantizer]], Scales[chromaQuantizers[0][quantizer]]
}

// readCoefficient reads the remaining part and the sign of a coefficient, and stores it.
//
// Parameters:
//   - r: the data.
//   - to: gets the coefficient.
//   - level: the level, which is not zero.
//   - most: for this level there is a remaining part.
//   - scale: the factor.
func (c *Codes) readCoefficient(r *bitio.Reader, to *int16, level, most, scale int32) {
	if level == most {
		more := max(r.VLC(c.Remaining), 0)
		if more > 23 {
			size := int(more) - 23
			more = 22 + (1<<size | int32(r.Bits(size)))
		}
		level += more
	}
	if r.Flag() {
		level = -level
	}
	*to = int16((level*scale + 8) >> 4)
}

// readGroup reads a group of 2x2 coefficients.
//
// Parameters:
//   - r: the data.
//   - block: gets the coefficients. The first one is the start of the group.
//   - code: the levels.
//   - second, third, last: the positions of the other coefficients.
//   - scale: the factor.
func (c *Codes) readGroup(r *bitio.Reader, block []int16, code int32, second, third, last int, scale int32) {
	if level := code >> 6; level != 0 {
		c.readCoefficient(r, &block[0], level, 3, scale)
	}
	if level := code >> 4 & 3; level != 0 {
		c.readCoefficient(r, &block[second], level, 2, scale)
	}
	if level := code >> 2 & 3; level != 0 {
		c.readCoefficient(r, &block[third], level, 2, scale)
	}
	if level := code & 3; level != 0 {
		c.readCoefficient(r, &block[last], level, 2, scale)
	}
}

// ReadBlock reads 4x4 coefficients. The result is false if only the first one can be different from zero.
//
// Parameters:
//   - r: the data.
//   - block: gets the coefficients that are not zero.
//   - stride: the distance between two rows of the block.
//   - first: the number of the table for the first 2x2 coefficients.
//   - table: 0 for the luma, and 1 for the chroma.
//   - meanScale: the factor for the first coefficient.
//   - lowScale: the factor for the two coefficients that are adjacent to the first one.
//   - scale: the factor for the other coefficients.
func (c *Codes) ReadBlock(r *bitio.Reader, block []int16, stride, first, table int, meanScale, lowScale, scale int32) bool {
	code := max(r.VLC(c.Firsts[first]), 0)
	groups := code & 7
	code >>= 3
	if level := code >> 6; level != 0 {
		c.readCoefficient(r, &block[0], level, 3, meanScale)
	}
	if code&0x3f == 0 && groups == 0 {
		return false
	}
	if level := code >> 4 & 3; level != 0 {
		c.readCoefficient(r, &block[1], level, 2, lowScale)
	}
	if level := code >> 2 & 3; level != 0 {
		c.readCoefficient(r, &block[stride], level, 2, lowScale)
	}
	if level := code & 3; level != 0 {
		c.readCoefficient(r, &block[stride+1], level, 2, scale)
	}
	if groups&4 != 0 {
		c.readGroup(r, block[2:], max(r.VLC(c.Middles[table]), 0), 1, stride, stride+1, scale)
	}
	if groups&2 != 0 { // The sequence of the second and the third coefficient is different here.
		c.readGroup(r, block[2*stride:], max(r.VLC(c.Middles[table]), 0), stride, 1, stride+1, scale)
	}
	if groups&1 != 0 {
		c.readGroup(r, block[2*stride+2:], max(r.VLC(c.Lasts[table]), 0), 1, stride, stride+1, scale)
	}
	return true
}
