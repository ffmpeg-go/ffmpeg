// Coefficients of VP3 and Theora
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
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec/blocks"
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// tokenBits is the number of bits that the tables for the tokens examine at a time.
const tokenBits = 11

// A packet has the tokens of all blocks for the first coefficient, then those for the second coefficient, and so on. The decoder puts
// them in one list, and keeps the position of each plane and coefficient. When it makes the pixels, it goes through all these parts of
// the list at the same time. The lower two bits of an element in the list are one of these types.
const (
	tokenEnd   = iota // The other bits are the number of blocks that have no more coefficients.
	tokenZeros        // The other bits are 7 bits for the number of zeros, and the coefficient after them.
	tokenOne          // The other bits are the coefficient.
)

// mostEnds is the largest number of blocks in one element of the list.
const mostEnds = math.MaxInt16 >> 2

// readEnds reads the number of blocks that a token ends.
//
// Parameters:
//   - r: the packet.
//   - token: the token, from 0 to 6.
func readEnds(r *bitio.Reader, token int32) int {
	return endTokens[token].base + int(r.Bits(endTokens[token].bits))
}

// readCoefficient reads the coefficient of a token, and the number of zeros before it.
//
// Parameters:
//   - r: the packet.
//   - token: the token, from 7 to 31.
func readCoefficient(r *bitio.Reader, token int32) (value int16, zeros int) {
	t := &coefficientTokens[token-int32(len(endTokens))]
	bits := int32(r.Bits(t.bits + t.zeroBits)) // The sign, the remaining size, and the remaining number of zeros.
	zeros = t.zeros + int(bits)&(1<<t.zeroBits-1)
	size, sign := t.base+bits>>t.zeroBits, int32(1)<<t.bits>>1
	if bits>>t.zeroBits&sign != 0 {
		size = sign - size
	}
	return int16(size), zeros
}

// packZeros returns the element of the list for a coefficient after zeros.
//
// Parameters: refer to the results of readCoefficient.
func packZeros(value int16, zeros int) int16 { return value<<9 | int16(zeros)<<2 | tokenZeros }

// packOne returns the element of the list for a coefficient.
//
// Parameters:
//   - value: the coefficient.
func packOne(value int16) int16 { return value<<2 | tokenOne }

// tokenReader reads the tokens of a frame.
type tokenReader struct {
	*decoder
	*bitio.Reader
	at      int        // The end of the list.
	ends    int        // The number of blocks that the last token ends in the next planes or for the next coefficients.
	changes [3][66]int // The differences between the numbers of blocks that have a token for a coefficient and for the previous one.
	counts  [3]int     // The numbers of blocks that have a token for the current coefficient.
}

// end adds blocks without more coefficients to the list. A large number needs more than one element.
//
// Parameters:
//   - count: the number of blocks.
func (r *tokenReader) end(count int) {
	for ; count > 0; count -= mostEnds {
		r.tokens[r.at] = int16(min(count, mostEnds)) << 2
		r.at++
	}
}

// read reads the tokens of a plane for one coefficient.
//
// Parameters:
//   - codes: the codes of the tokens.
//   - plane: the number of the plane.
//   - index: the number of the coefficient.
func (r *tokenReader) read(codes *bitio.VLC, plane, index int) error {
	r.counts[plane] += r.changes[plane][index]
	r.next[plane][index] = r.at
	count, changes := r.counts[plane], &r.changes[plane]
	if count < 0 {
		return picture.Invalid("number of coefficients")
	}
	ended := min(r.ends, count)
	r.ends -= ended
	r.end(ended)
	for done := ended; done < count && r.Left() > 0; {
		token := r.VLC(codes)
		if token < 0 {
			return picture.Invalid("token")
		}
		if token < int32(len(endTokens)) {
			ends := readEnds(r.Reader, token)
			if ends == 0 {
				ends = math.MaxInt // All blocks end.
			}
			now := min(ends, count-done)
			r.ends = ends - now
			r.end(now)
			done += now
			ended += now
			continue
		}
		value, zeros := readCoefficient(r.Reader, token)
		if zeros != 0 {
			r.tokens[r.at] = packZeros(value, zeros)
			// The block has no token for the coefficients that are zero.
			changes[index+1]--
			changes[min(index+zeros, 64)+1]++
		} else {
			if index == 0 {
				r.means[r.coded[plane][done]] = value
			}
			r.tokens[r.at] = packOne(value)
		}
		r.at++
		done++
	}
	changes[index+1] -= ended
	return nil
}

// tables returns the codes of the tokens for all coefficients after the first one.
//
// Parameters:
//   - number: the number in the packet.
func (s *settings) tables(number int) (tables [64]*bitio.VLC) {
	group := 1
	for i := 1; i < len(tables); i++ {
		switch i {
		case 6, 15, 28:
			group++
		}
		tables[i] = s.codes[16*group+number]
	}
	return tables
}

// readTokens reads the coefficients of a frame.
//
// Parameters:
//   - packet: the packet.
func (d *decoder) readTokens(packet *bitio.Reader) error {
	errSize := picture.Invalid("size of the packet")
	r := tokenReader{decoder: d, Reader: packet}
	for i := range d.coded {
		r.counts[i] = len(d.coded[i])
	}
	if r.Left() < 16 {
		return errSize
	}
	luma, chroma := d.settings.codes[r.Bits(4)], d.settings.codes[r.Bits(4)]
	if err := r.read(luma, 0, 0); err != nil {
		return err
	}
	if r.Left() < 8 {
		return errSize
	}
	if err := r.read(chroma, 1, 0); err != nil {
		return err
	}
	if err := r.read(chroma, 2, 0); err != nil {
		return err
	}
	for i := range d.planes {
		d.predictMeans(&d.planes[i])
	}
	if r.Left() < 8 {
		return errSize
	}
	lumas, chromas := d.settings.tables(int(r.Bits(4))), d.settings.tables(int(r.Bits(4)))
	for i := 1; i < 64; i++ {
		for plane, codes := range [3]*bitio.VLC{lumas[i], chromas[i], chromas[i]} {
			if err := r.read(codes, plane, i); err != nil {
				return err
			}
		}
	}
	return nil
}

// These are the blocks that can predict the first coefficient of a block.
const (
	fromLeft = 1 << iota
	fromAboveRight
	fromAbove
	fromAboveLeft
)

// meanWeights has the weights of the blocks in units of 1/128. The first index is a sum of the constants above. The sequence of the
// weights is above left, above, above right, left.
var meanWeights = [16][4]int32{
	fromLeft:                                              {0, 0, 0, 128},
	fromAboveRight:                                        {0, 0, 128, 0},
	fromAboveRight | fromLeft:                             {0, 0, 53, 75},
	fromAbove:                                             {0, 128, 0, 0},
	fromAbove | fromLeft:                                  {0, 64, 0, 64},
	fromAbove | fromAboveRight:                            {0, 128, 0, 0},
	fromAbove | fromAboveRight | fromLeft:                 {0, 0, 53, 75},
	fromAboveLeft:                                         {128, 0, 0, 0},
	fromAboveLeft | fromLeft:                              {0, 0, 0, 128},
	fromAboveLeft | fromAboveRight:                        {64, 0, 64, 0},
	fromAboveLeft | fromAboveRight | fromLeft:             {0, 0, 53, 75},
	fromAboveLeft | fromAbove:                             {0, 128, 0, 0},
	fromAboveLeft | fromAbove | fromLeft:                  {-104, 116, 0, 116},
	fromAboveLeft | fromAbove | fromAboveRight:            {24, 80, 24, 0},
	fromAboveLeft | fromAbove | fromAboveRight | fromLeft: {-104, 116, 0, 116},
}

// These are the references of a block. A first coefficient is only similar to those of blocks with the same reference.
const (
	inside = iota
	previous
	golden
	noReference
	references = noReference
)

// kindReferences has the reference of each type.
var kindReferences = [kindCopy + 1]uint8{
	kindStill: previous, kindInside: inside, kindDelta: previous, kindLast: previous, kindSecondLast: previous,
	kindGoldenStill: golden, kindGoldenDelta: golden, kindFour: previous, kindCopy: noReference,
}

// predictMeans adds the predictions to the first coefficients of a plane.
//
// Parameters:
//   - p: the plane.
func (d *decoder) predictMeans(p *plane) {
	var last [references]int16
	for y := range p.rows {
		at := p.first + y*p.columns
		kinds, means := d.kinds[at:][:p.columns], d.means[at:][:p.columns]
		var above []uint8
		var meansAbove []int16
		if y > 0 {
			above, meansAbove = d.kinds[at-p.columns:][:p.columns], d.means[at-p.columns:][:p.columns]
		}
		for x, kind := range kinds {
			reference := kindReferences[kind]
			if reference == noReference {
				continue
			}
			from := 0
			var left, up, upLeft, upRight int32
			if x > 0 && kindReferences[kinds[x-1]] == reference {
				left = int32(means[x-1])
				from |= fromLeft
			}
			if y > 0 {
				if kindReferences[above[x]] == reference {
					up = int32(meansAbove[x])
					from |= fromAbove
				}
				if x > 0 && kindReferences[above[x-1]] == reference {
					upLeft = int32(meansAbove[x-1])
					from |= fromAboveLeft
				}
				if x+1 < len(above) && kindReferences[above[x+1]] == reference {
					upRight = int32(meansAbove[x+1])
					from |= fromAboveRight
				}
			}
			prediction := int32(last[reference])
			if from != 0 {
				w := &meanWeights[from]
				prediction = (w[0]*upLeft + w[1]*up + w[2]*upRight + w[3]*left) / 128
				if from&^fromAboveRight == fromAboveLeft|fromAbove|fromLeft {
					// The prediction is a slope. Use the nearest block instead if the result is much different.
					for _, v := range [...]int32{up, left, upLeft} {
						if difference := prediction - v; difference > 128 || difference < -128 {
							prediction = v
							break
						}
					}
				}
			}
			means[x] += int16(prediction)
			last[reference] = means[x]
		}
	}
}

// takeBlock takes the coefficients of the next block of a plane from the list. It returns the index of the last one, or 64 and more if
// the list has too many zeros.
//
// Parameters:
//   - b: gets the coefficients. All elements must be zero.
//   - plane: the number of the plane.
//   - mean: the first coefficient after the multiplication.
//   - factors: the factors for the other coefficients.
func (d *decoder) takeBlock(b *blocks.Block, plane int, mean int16, factors *[64]int16) int {
	next := &d.next[plane]
	i := 0
	for i < 64 {
		token := d.tokens[next[i]]
		switch token & 3 {
		case tokenEnd:
			if token >= 2<<2 {
				d.tokens[next[i]] -= 1 << 2
			} else {
				next[i]++
			}
			b[0] = mean
			return i
		case tokenZeros:
			next[i]++
			if i += int(token>>2) & 0x7f; i > 63 {
				return i
			}
			at := blocks.Zigzag[i] & 63
			b[at] = token >> 9 * factors[at]
		default:
			next[i]++
			at := blocks.Zigzag[i] & 63
			b[at] = token >> 2 * factors[at]
		}
		i++
	}
	b[0] = mean
	return 63
}
