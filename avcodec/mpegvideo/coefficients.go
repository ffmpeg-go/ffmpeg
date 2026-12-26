// Coefficients in MPEG-1 and MPEG-2 video
// Copyright (c) 2000, 2001 Fabrice Bellard
// Copyright (c) 2002-2013 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libavcodec/mpeg12.c and libavcodec/mpeg12dec.c in FFmpeg 9.1.

package mpegvideo

import (
	"github.com/avsuite-go/ffmpeg/avcodec/blocks"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// lastCoefficient is the position of the last coefficient in the order of the stream.
const lastCoefficient = 63

// blockReader reads the coefficients of blocks.
type blockReader struct {
	bitio.Reader
	isMPEG2   bool
	order     *[64]uint8 // The position in the block for each coefficient in the stream.
	intraBook *coefficientBook
	precision int    // The number of bits that the mean values have in addition to 8.
	scale     int32  // The scale of the quantizer.
	means     [3]int // The mean value of the last block for each color component, for the next difference.
}

// resetMeans sets the mean values to the middle of the range. The next intra block then has the difference from this value.
func (r *blockReader) resetMeans() {
	middle := 128 << r.precision
	r.means = [3]int{middle, middle, middle}
}

// readMean reads the difference to the mean value of the last block, and returns the new mean value.
//
// Parameters:
//   - component: the color component.
func (r *blockReader) readMean(component int) int {
	book := chromaSizeBook
	if component == 0 {
		book = lumaSizeBook
	}
	if size := int(r.VLC(book)); size > 0 {
		difference := int(r.Bits(size))
		if difference>>(size-1) == 0 {
			difference -= 1<<size - 1
		}
		r.means[component] += difference
	}
	return r.means[component]
}

// readIntra reads a block that uses no other picture. The result is false if the block is damaged.
//
// Parameters:
//   - b: gets the coefficients.
//   - component: the color component.
//   - matrix: the weights of the coefficients.
func (r *blockReader) readIntra(b *blocks.Block, component int, matrix *[64]uint16) bool {
	*b = blocks.Block{}
	mean := r.readMean(component)
	if r.isMPEG2 {
		b[0] = int16(mean << (3 - r.precision))
		_, ok := r.readCoefficients(b, 0, r.intraBook, matrix, 0)
		return ok
	}
	b[0] = int16(mean * int(matrix[0]))
	_, ok := r.readCoefficients(b, 0, coefficientBooks[0], matrix, 0)
	return ok
}

// readDifference reads a block that contains the difference from the prediction. It returns the position of the last
// coefficient. The second result is false if the block is damaged.
//
// Parameters:
//   - b: gets the coefficients.
//   - matrix: the weights of the coefficients.
func (r *blockReader) readDifference(b *blocks.Block, matrix *[64]uint16) (last int, ok bool) {
	*b = blocks.Block{}
	first := -1
	if start := r.Peek(2); start&2 != 0 {
		// The end of the block cannot be here. Thus its code is the first coefficient with the value 1 or -1.
		r.Skip(2)
		first = 0
		b[0] = r.weigh(1, start&1 != 0, matrix[0], 1)
	}
	return r.readCoefficients(b, first, coefficientBooks[0], matrix, 1)
}

// weigh calculates a coefficient.
//
// Parameters:
//   - level: the absolute value in the stream.
//   - negative: the coefficient is negative.
//   - weight: the weight of the coefficient.
//   - bias: 0 for an intra block and 1 for other blocks.
func (r *blockReader) weigh(level int32, negative bool, weight uint16, bias int32) int16 {
	v := (2*level + bias) * r.scale * int32(weight) >> 5
	if !r.isMPEG2 {
		v = (v - 1) | 1
	}
	if negative {
		v = -v
	}
	return int16(v)
}

// readCoefficients reads the coefficients up to the end of a block. The results are the same as for [blockReader.readDifference].
//
// Parameters:
//   - b: gets the coefficients.
//   - at: the position of the last coefficient that the block already has.
//   - book: the meaning of the codes.
//   - matrix, bias: refer to [blockReader.weigh].
func (r *blockReader) readCoefficients(b *blocks.Block, at int, book *coefficientBook, matrix *[64]uint16, bias int32) (int, bool) {
	parity := 1 ^ b[0] // An MPEG-2 block has an odd sum. If not, the last coefficient changes.
	for {
		window := r.Peek(32)
		c := &book.short[window>>23]
		if window < uint32(len(book.long))<<16 {
			c = &book.long[window>>16]
		}
		window <<= c.length
		used, level, negative := int(c.length), int32(c.level), false
		switch c.level {
		case endLevel:
			r.Skip(used)
			if r.isMPEG2 {
				b[lastCoefficient] ^= parity & 1
			}
			return at, true
		case escapeLevel:
			at += int(window>>26) + 1
			window <<= 6
			if r.isMPEG2 {
				level = int32(window) >> 20
				used += 6 + 12
			} else {
				level = int32(window) >> 24
				used += 6 + 8
				if level == 0 || level == -128 {
					level = 2*level + int32(window>>16&0xFF)
					used += 8
				}
			}
			negative = level < 0
			level = max(level, -level)
		default:
			at += int(c.step)
			negative = window>>31 != 0
			used++
		}
		if at > lastCoefficient {
			return at, false
		}
		r.Skip(used)
		position := r.order[at] & 63
		v := r.weigh(level, negative, matrix[position], bias)
		b[position] = v
		parity ^= v
	}
}
