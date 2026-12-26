// The coding passes of the code blocks of JPEG 2000
// Copyright (c) 2007 Kamil Nowosad
// Copyright (c) 2013 Nicolas Bertrand <nicoinattendu@gmail.com>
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

// Ported to Go from libavcodec/jpeg2000.c and libavcodec/jpeg2000dec.c in FFmpeg 9.1.

package jpeg2000

const (
	blockSize  = 4096 // The most coefficients in a code block.
	stripeRows = 4    // The number of rows in a stripe.
	signBit    = 1 << 31
	mostFlags  = 3 * (1024 + 2) // The most flags of a block, with an unused column and stripe on each side.
)

// The flags of a column with four coefficients in a stripe are in one number. Bits 0 to 17 tell which coefficients in the column,
// and around it, are not zero. There are three bits for each row, and the first row is the one above the stripe:
//
//	 0  1  2
//	 3  4  5
//	 ...
//	15 16 17
//
// The other flags are for the rows of the column. Those of the next row are always three bits higher.
const (
	flagUsed     = 1 << 4  // The coefficient in the first row is not zero.
	flagAbove    = 1 << 18 // The coefficient above the stripe is negative.
	flagNegative = 1 << 19
	flagRefined  = 1 << 20 // The coefficient was in a refinement pass.
	flagVisited  = 1 << 21 // The current significance pass decoded the coefficient.
	flagBelow    = 1 << 31 // The coefficient below the stripe is negative.

	aroundMask   = 1<<9 - 1 - flagUsed                    // The coefficients around the one in the first row.
	usedMask     = flagUsed * (1 + 1<<3 + 1<<6 + 1<<9)    // flagUsed for all rows.
	visitedMask  = flagVisited * (1 + 1<<3 + 1<<6 + 1<<9) // flagVisited for all rows.
	visitedShift = 17                                     // The distance from flagUsed to flagVisited.
)

// The contexts for the first bit of a coefficient. The indexes are the position of the band and the coefficients around the
// coefficient. Refer to aroundMask.
var firstContexts = makeFirstContexts()

// makeFirstContexts makes the table of contexts for the first bit of a coefficient.
func makeFirstContexts() (table [4][512]uint8) {
	for position := range table {
		for flags := range 512 {
			count := func(bits ...int) (n int) {
				for _, b := range bits {
					n += flags >> b & 1
				}
				return n
			}
			rows, columns, corners := count(3, 5), count(1, 7), count(0, 2, 6, 8)
			if position == 1 {
				rows, columns = columns, rows
			}
			context := 0
			if position < 3 {
				switch {
				case rows == 2:
					context = 8
				case rows == 1 && columns > 0:
					context = 7
				case rows == 1:
					context = 5 + min(corners, 1)
				case columns > 0:
					context = 2 + columns
				default:
					context = min(corners, 2)
				}
			} else {
				sides := rows + columns
				switch corners {
				case 0:
					context = min(sides, 2)
				case 1:
					context = 3 + min(sides, 2)
				case 2:
					context = 6 + min(sides, 1)
				default:
					context = 8
				}
			}
			table[position][flags] = uint8(context)
		}
	}
	return table
}

// A signContext is the context for the sign of a coefficient.
type signContext struct {
	context uint8
	flip    uint8 // One if the usual sign is negative.
}

// The index of signContexts has bits for the coefficients at the left, right, upper and lower side. First are the four bits
// that tell if the coefficient is not zero, and then the four bits that tell if it is negative.
var signContexts = makeSignContexts()

// makeSignContexts makes the table of contexts for the sign.
func makeSignContexts() (table [256]signContext) {
	for i := range table {
		// direction returns the sign of the sum of two coefficients.
		direction := func(side int) int {
			sum := 0
			for j := side; j < side+2; j++ {
				if i>>j&1 != 0 {
					sum += 1 - 2*(i>>(4+j)&1)
				}
			}
			return min(max(sum, -1), 1)
		}
		row, column := direction(0), direction(2)
		s := signContext{}
		if row < 0 || row == 0 && column < 0 {
			row, column, s.flip = -row, -column, 1
		}
		if row > 0 {
			s.context = uint8(12 + column)
		} else {
			s.context = uint8(9 + column)
		}
		table[i] = s
	}
	return table
}

// A blockDecoder decodes code blocks. Bit 31 of a coefficient is the sign, and the other bits are the magnitude.
type blockDecoder struct {
	arithmeticDecoder
	coefficients [blockSize]uint32
	flags        [mostFlags]uint32
	width        int
	height       int
	isCausal     bool // A stripe does not use the stripe below it.
	fast         fastDecoder
}

// decode decodes the coefficients of a code block.
//
// Parameters:
//   - b: the block.
//   - position: the position of the band. Refer to [band].
//   - planes: the number of magnitude bits in the band.
//   - shift: the additional bits of a region of interest.
//   - firstShift: the same for the first component.
//
// The result is false if the block has no coefficients. After an error, the block contains the coefficients before it.
func (d *blockDecoder) decode(b *codeBlock, position uint8, planes, shift, firstShift int) bool {
	d.width, d.height, d.isCausal = b.width, b.height, b.style&styleCausal != 0
	if b.length == 0 {
		return false
	}
	clear(d.coefficients[:d.width*d.height])
	clear(d.flags[:(d.width+2)*((d.height+stripeRows-1)/stripeRows+2)])
	d.data = b.data[:b.length]
	d.resetStates()
	d.start(0)
	const highestBit = 30
	bit := highestBit - 1 - b.zeroPlanes + firstShift - shift // FFmpeg calculates the planes of all components with firstShift.
	contexts := &firstContexts[position]
	end := endNone
	for pass := range b.passes {
		if bit < -1 || bit > highestBit-1 {
			return true
		}
		switch pass % 3 {
		case 0:
			d.cleanUp(bit+1, contexts)
			if b.style&styleSymbols != 0 {
				for range 4 { // The four bits are always 0xA.
					d.decodeBit(contextUniform)
				}
			}
			bit--
		case 1:
			d.findSignificant(bit+1, contexts, end == endRaw)
		case 2:
			d.refine(bit+1, end == endRaw)
		}
		if b.style&styleReset != 0 {
			d.resetStates()
		}
		if next := segmentEnd(b.style, pass); next != endNone && pass+1 < b.passes {
			index := 0
			for i := range pass {
				if segmentEnd(b.style, i) != endNone {
					index++
				}
			}
			if index >= len(b.starts) {
				return true
			}
			d.start(b.starts[index])
			end = next
		}
	}
	if shift != 0 {
		background := uint32(1)<<(31-planes) - 1 // The bits below the ones of the band.
		for i, v := range d.coefficients[:d.width*d.height] {
			if magnitude := v &^ signBit; magnitude&^background == 0 {
				d.coefficients[i] = magnitude<<shift | v&signBit
			}
		}
	}
	return true
}

// decodeSign reads the sign of a coefficient that is not zero.
//
// Parameters:
//   - at: the index of the flags.
//   - row: the row in the stripe.
//
// The result is the value of signBit or zero.
func (d *blockDecoder) decodeSign(at, row int) uint32 {
	shift := 3 * uint(row)
	f := d.flags[at] >> shift
	index := f>>3&1 | f>>4&2 | f<<1&4 | f>>4&8
	index |= d.flags[at-1] >> shift >> 19 & 1 << 4
	index |= d.flags[at+1] >> shift >> 19 & 1 << 5
	if row == 0 {
		index |= f >> 18 & 1 << 6
	} else {
		index |= f >> 16 & 1 << 6
	}
	if row == stripeRows-1 {
		index |= d.flags[at] >> 31 << 7
	} else {
		index |= f >> 22 & 1 << 7
	}
	s := signContexts[index&0xFF]
	return (d.arithmeticDecoder.decode(s.context) ^ uint32(s.flip)) << 31
}

// decodeBit reads a bit with an arithmetic code.
//
// Parameters:
//   - context: the context.
func (d *blockDecoder) decodeBit(context uint8) uint32 { return d.arithmeticDecoder.decode(context) }

// setUsed changes the flags around a coefficient that is not zero.
//
// Parameters:
//   - at: the index of the flags.
//   - row: the row in the stripe.
//   - sign: the sign, which is one for a negative value.
func (d *blockDecoder) setUsed(at, row int, sign uint32) {
	shift, stride := 3*uint(row), d.width+2
	d.flags[at-1] |= 1 << 5 << shift
	d.flags[at] |= (flagUsed | sign*flagNegative) << shift
	d.flags[at+1] |= 1 << 3 << shift
	if row == 0 && !d.isCausal {
		above := d.flags[at-stride-1:][:3]
		above[0] |= 1 << 17
		above[1] |= 1<<16 | sign*flagBelow
		above[2] |= 1 << 15
	}
	if row == stripeRows-1 {
		below := d.flags[at+stride-1:][:3]
		below[0] |= 1 << 2
		below[1] |= 1<<1 | sign*flagAbove
		below[2] |= 1
	}
}

// findSignificant does a significance pass, which reads the next bit of the zero coefficients that have a different coefficient
// around them.
//
// Parameters:
//   - bit: the number of the bit.
//   - contexts: the contexts for the band.
//   - isRaw: true if the pass has no arithmetic code.
func (d *blockDecoder) findSignificant(bit int, contexts *[512]uint8, isRaw bool) {
	value := uint32(3) << bit >> 1
	for top := 0; top < d.height; top += stripeRows {
		rows := min(stripeRows, d.height-top)
		at := (top/stripeRows+1)*(d.width+2) + 1
		for x := range d.width {
			if d.flags[at+x] == 0 {
				continue
			}
			for row := range rows {
				shift := 3 * uint(row)
				f := d.flags[at+x] >> shift
				if f&(flagUsed|flagVisited) != 0 || f&aroundMask == 0 {
					continue
				}
				var isUsed bool
				if isRaw {
					isUsed = d.raw() != 0
				} else {
					isUsed = d.decodeBit(contexts[f&aroundMask]) != 0
				}
				if isUsed {
					var sign uint32
					if isRaw {
						sign = d.raw() << 31
					} else {
						sign = d.decodeSign(at+x, row)
					}
					d.coefficients[(top+row)*d.width+x] = sign | value
					d.setUsed(at+x, row, sign>>31)
				}
				d.flags[at+x] |= flagVisited << shift
			}
		}
	}
}

// refine does a refinement pass, which reads the next bit of the coefficients that were not zero before the last significance
// pass.
//
// Parameters:
//   - bit: the number of the bit.
//   - isRaw: true if the pass has no arithmetic code.
func (d *blockDecoder) refine(bit int, isRaw bool) {
	one := uint32(1) << bit
	for top := 0; top < d.height; top += stripeRows {
		at := (top/stripeRows+1)*(d.width+2) + 1
		for x := range d.width {
			f := d.flags[at+x]
			if f&usedMask&^(f>>visitedShift) == 0 {
				continue
			}
			for row := range stripeRows {
				g := f >> (3 * uint(row))
				if g&(flagUsed|flagVisited) != flagUsed {
					continue
				}
				var v uint32
				if isRaw {
					v = d.raw()
				} else {
					context := uint8(14)
					if g&flagRefined != 0 {
						context = 16
					} else if g&aroundMask != 0 {
						context = 15
					}
					v = d.decodeBit(context)
				}
				c := &d.coefficients[(top+row)*d.width+x]
				*c = (*c|one>>1)&^one | v<<bit
			}
			d.flags[at+x] = f | (f&usedMask&^(f>>visitedShift))<<16
		}
	}
}

// cleanUp does a cleanup pass, which reads the next bit of all other coefficients.
//
// Parameters:
//   - bit: the number of the bit.
//   - contexts: the contexts for the band.
func (d *blockDecoder) cleanUp(bit int, contexts *[512]uint8) {
	value := uint32(3) << bit >> 1
	for top := 0; top < d.height; top += stripeRows {
		rows := min(stripeRows, d.height-top)
		at := (top/stripeRows+1)*(d.width+2) + 1
		for x := range d.width {
			row, isUsed := 0, false
			if d.flags[at+x] == 0 && rows == stripeRows {
				// One bit tells if all four coefficients stay zero.
				if d.decodeBit(contextRun) == 0 {
					continue
				}
				row = int(d.decodeBit(contextUniform)<<1 | d.decodeBit(contextUniform))
				isUsed = true
			}
			for ; row < rows; row++ {
				f := d.flags[at+x] >> (3 * uint(row))
				if !isUsed && (f&(flagUsed|flagVisited) != 0 || d.decodeBit(contexts[f&aroundMask]) == 0) {
					continue
				}
				isUsed = false
				sign := d.decodeSign(at+x, row)
				d.coefficients[(top+row)*d.width+x] = sign | value
				d.setUsed(at+x, row, sign>>31)
			}
			d.flags[at+x] &^= visitedMask
		}
	}
}
