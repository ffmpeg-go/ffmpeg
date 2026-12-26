// Coefficients of VP7 and VP8
// Copyright (C) 2010 David Conrad
// Copyright (C) 2010 Ronald S. Bultje
// Copyright (C) 2010 Fiona Glaser
// Copyright (C) 2012 Daniel Kang
// Copyright (C) 2014 Peter Ross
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

// Ported to Go from libavcodec/vp8.c in FFmpeg 9.1.

package vp8

import "github.com/avsuite-go/ffmpeg/avcodec/vpx"

// These are the kinds of blocks with coefficients. The probabilities depend on the kind.
const (
	kindWithoutFirst = iota // Luma without the first coefficients, which are in the block with the mean values.
	kindMeans
	kindChroma
	kindLuma
)

// residue has the coefficients of a macroblock.
type residue struct {
	blocks [6][4][16]int16 // Four rows of luma, and then the two planes of chroma. All blocks are zero between two macroblocks.
	means  [16]int16
	sizes  [6][4]uint8 // The number of coefficients. The number 1 shows that only the first one is not zero.
}

// meanPredictor predicts the mean value of all pixels in VP7.
type meanPredictor struct {
	value int16
	count int // The number of equal values after each other.
}

// add adds the prediction to a value, and keeps the value for the next prediction. It returns false if there is no prediction.
//
// Parameters:
//   - value: the value.
func (p *meanPredictor) add(value *int16) bool {
	hasPrediction := p.count > 3
	if hasPrediction {
		*value += p.value
	}
	v := *value
	switch {
	case p.value == 0 || v == 0 || (p.value^v) < 0:
		p.count = 0
	case p.value == v:
		p.count++
	}
	p.value = v
	return hasPrediction
}

// readResidue decodes the coefficients of a macroblock.
//
// Parameters:
//   - c: the coder.
//   - m: the macroblock. The function sets the field skip if all coefficients are zero.
//   - x: the number of the column.
func (d *decoder) readResidue(c *vpx.Coder, m *macroblock, x int) {
	above, left := &d.aboveFull[x], &d.leftFull
	q, r, tokens := &d.quantizers[m.segment], &d.residue, &d.model.tokens
	total, first, kind := 0, 0, kindLuma
	extra := uint8(0)
	if m.mode != modeSmall && (d.rules.alwaysHasMeans || m.mode != modeSplit) {
		size := d.readBlock(c, &r.means, &tokens[kindMeans], 0, above[8]+left[8], &q.means, &zigzag)
		above[8] = uint8(min(size, 1))
		left[8] = above[8]
		if d.rules.alwaysHasMeans && m.mode > modeSmall && d.means[m.reference-1].add(&r.means[0]) {
			size |= 1
		}
		if size > 0 {
			total, extra = size, 1
			d.rules.transforms.spread(r, size == 1)
		}
		first, kind = 1, kindWithoutFirst
	}
	for i := range 16 {
		x, y := i&3, i>>2
		size := d.readBlock(c, &r.blocks[y][x], &tokens[kind], first, above[x]+left[y], &q.luma, &d.model.order)
		r.sizes[y][x] = uint8(size) + extra
		above[x] = uint8(min(size, 1))
		left[y] = above[x]
		total += size
	}
	for i := range 8 {
		plane, x, y := i>>2, i&1, i>>1&1
		a, l := &above[4+2*x+plane], &left[4+2*y+plane]
		size := d.readBlock(c, &r.blocks[4+plane][i&3], &tokens[kindChroma], 0, *a+*l, &q.chroma, &d.model.order)
		r.sizes[4+plane][i&3] = uint8(size)
		*a = uint8(min(size, 1))
		*l = *a
		total += size
	}
	m.skip = total == 0
}

// skipContexts changes the contexts after a macroblock without coefficients.
//
// Parameters:
//   - m: the macroblock.
//   - x: the number of the column.
func (d *decoder) skipContexts(m *macroblock, x int) {
	above, left := &d.aboveFull[x], &d.leftFull
	clear(above[:8])
	clear(left[:8])
	if m.mode != modeSmall && m.mode != modeSplit {
		above[8], left[8] = 0, 0
	}
}

// readBlock decodes the coefficients of a block. It returns the position after the last coefficient, or 0 if there are none.
//
// Parameters:
//   - c: the coder.
//   - block: gets the coefficients.
//   - tokens: the probabilities for each position and context.
//   - i: the position of the first coefficient.
//   - context: the number of adjacent blocks with coefficients.
//   - factors: the factors for the first coefficient and the others.
//   - order: the sequence of the coefficients.
func (d *decoder) readBlock(c *vpx.Coder, block *[16]int16, tokens *[17][3][11]uint8, i int, context uint8, factors *[2]int32, order *[16]uint8) int {
	const bitsOfSymbol = 7 // A symbol does not use more bits.
	var symbol bool
	p := &tokens[i][context]
	if c.Left < 15 {
		c.Fill()
	}
	if c.State, symbol = c.Decide(p[0]); !symbol {
		return 0
	}
	factor := factors[min(i, 1)]
	for {
		if c.Left < 15+3*bitsOfSymbol {
			c.Fill() // This is sufficient for the subsequent four symbols.
		}
		if c.State, symbol = c.Decide(p[1]); !symbol {
			// The coefficient is zero.
			if i++; i == 16 {
				return i // This is not correct, because the last coefficient cannot be zero.
			}
			p, factor = &tokens[i][0], factors[1]
			if d.rules.endsAfterZero {
				if c.State, symbol = c.Decide(p[0]); !symbol {
					return i
				}
			}
			continue
		}
		value := int32(1)
		next := &tokens[i+1]
		if c.State, symbol = c.Decide(p[2]); symbol {
			value = readLarge(c, p)
			p = &next[2]
			if c.Left < 15+bitsOfSymbol {
				c.Fill()
			}
		} else {
			p = &next[1]
		}
		if c.State, symbol = c.Decide(128); symbol {
			value = -value
		}
		block[order[i&15]&15] = int16(value * factor)
		factor = factors[1]
		if i++; i == 16 {
			return i
		}
		if c.State, symbol = c.Decide(p[0]); !symbol {
			return i
		}
	}
}

// readLarge decodes a coefficient that is 2 or more, without its sign.
//
// Parameters:
//   - c: the coder.
//   - p: the probabilities.
func readLarge(c *vpx.Coder, p *[11]uint8) int32 {
	if !c.Bit(p[3]) {
		if !c.Bit(p[4]) {
			return 2
		}
		return 3 + int32(c.Number(p[5]))
	}
	if !c.Bit(p[6]) {
		if !c.Bit(p[7]) {
			return 5 + int32(c.Number(159))
		}
		value := 7 + 2*int32(c.Number(165))
		return value + int32(c.Number(145))
	}
	i := c.Number(p[8])
	i = 2*i + c.Number(p[9+i])
	value := int32(0)
	for _, bit := range largeNumbers[i].bits {
		value = 2*value + int32(c.Number(bit))
	}
	return largeNumbers[i].base + value
}

// addResidue adds the coefficients of a plane to the pixels and clears them.
//
// Parameters:
//   - plane: the number of the plane.
//   - pix: the pixels, from the first one of the macroblock.
//   - stride: the distance between two rows of pixels.
func (d *decoder) addResidue(plane int, pix []uint8, stride int) {
	if plane > 0 {
		for i := range 4 {
			d.addBlock(3+plane, i, pix[i>>1*4*stride+i&1*4:], stride)
		}
		return
	}
	for y := range 4 {
		for x := range 4 {
			d.addBlock(y, x, pix[4*(y*stride+x):], stride)
		}
	}
}

// addBlock adds the coefficients of one block to the pixels.
//
// Parameters:
//   - row, column: the position in the field blocks of [residue].
//   - pix, stride: refer to [decoder.addResidue].
func (d *decoder) addBlock(row, column int, pix []uint8, stride int) {
	block := &d.residue.blocks[row][column]
	switch d.residue.sizes[row][column] {
	case 0:
	case 1:
		d.rules.transforms.addFirst(pix, stride, block)
	default:
		d.rules.transforms.add(pix, stride, block)
	}
}
