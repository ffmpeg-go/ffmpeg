// Coefficients of the VP9 decoder
// Copyright (C) 2013 Ronald S. Bultje <rsbultje gmail com>
// Copyright (C) 2013 Clément Bœsch <u pkh me>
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

// Ported to Go from libavcodec/vp9block.c in FFmpeg 9.1.

package vp9

import "github.com/avsuite-go/ffmpeg/avcodec/vpx"

// The kinds of transforms. The first word is for the vertical direction and the second word is for the horizontal direction.
const (
	cosineCosine = iota
	cosineSine
	sineCosine
	sineSine
)

// transformKinds has the kind of the transform for each mode of a block.
var transformKinds = [14]uint8{
	modeVertical: sineCosine, modeVerticalRight: sineCosine, modeVerticalLeft: sineCosine,
	modeHorizontal: cosineSine, modeHorizontalDown: cosineSine, modeHorizontalUp: cosineSine,
	modeDownRight: sineSine, modeGradient: sineSine,
}

// scanOrder is a sequence of the coefficients in a transform block.
type scanOrder struct {
	steps   []scanStep
	extents []extent // For each number of coefficients.
	bands   *[6]int16
}

// scanStep is one coefficient in a sequence.
type scanStep struct {
	at        uint16
	neighbors [2]uint16 // The coefficients that select the probabilities for the subsequent coefficient.
}

// extent is the part of a transform block that can have coefficients that are not zero. The coefficients at the start of the
// block have the lowest frequencies.
type extent struct{ rows, columns uint8 }

// bandSizes has the numbers of coefficients that use the same probabilities.
var bandSizes = [4][6]int16{
	{1, 2, 3, 4, 3, 16 - 13}, {1, 2, 3, 4, 11, 64 - 21}, {1, 2, 3, 4, 11, 256 - 21}, {1, 2, 3, 4, 11, 1024 - 21},
}

// scanOrders has the sequences for each size and kind of the transform.
var scanOrders = func() (orders [4][4]scanOrder) {
	diagonal := [4][]uint16{diagonalOrder4, diagonalOrder8, diagonalOrder16, diagonalOrder32}
	column := [3][]uint16{columnOrder4, columnOrder8, columnOrder16}
	row := [3][]uint16{rowOrder4, rowOrder8, rowOrder16}
	for size := range orders {
		all := newScanOrder(size, diagonal[size], 1, 4<<uint(size))
		orders[size] = [4]scanOrder{all, all, all, all}
		if size < transform32 {
			orders[size][cosineSine] = newScanOrder(size, column[size], 1, 1)
			orders[size][sineCosine] = newScanOrder(size, row[size], 4<<uint(size), 4<<uint(size))
		}
	}
	return orders
}()

// newScanOrder finds the neighbors of the coefficients in a sequence.
//
// Parameters:
//   - size: the size of the transform.
//   - positions: the positions of the coefficients.
//   - left, above: the distances to the two neighbors. A coefficient at an edge uses the neighbor at the same edge.
func newScanOrder(size int, positions []uint16, left, above int) scanOrder {
	o := scanOrder{steps: make([]scanStep, len(positions)), extents: make([]extent, len(positions)+1), bands: &bandSizes[size]}
	length := 4 << uint(size)
	var e extent
	for i, at := range positions {
		o.steps[i].at = at
		row, column := int(at)/length, int(at)%length
		e.rows, e.columns = max(e.rows, uint8(row+1)), max(e.columns, uint8(column+1))
		o.extents[i+1] = e
		if i == 0 {
			continue
		}
		neighbors := [2]int{int(at) - above, int(at) - left}
		if row == 0 {
			neighbors = [2]int{int(at) - 1, int(at) - 1}
		} else if column == 0 {
			neighbors = [2]int{int(at) - length, int(at) - length}
		}
		o.steps[i-1].neighbors = [2]uint16{uint16(neighbors[0]), uint16(neighbors[1])}
	}
	return o
}

// clearNonzero shows the next blocks that the current block has no coefficients.
func (t *tile) clearNonzero() {
	for plane := range 3 {
		above, left := t.nonzero(plane)
		clear(above)
		clear(left)
	}
}

// nonzero returns the flags that show which transform blocks have coefficients, for units of 4 samples. The first list is for
// the blocks above, and the second list is for the blocks at the left side.
//
// Parameters:
//   - plane: the plane.
func (t *tile) nonzero(plane int) (above, left []bool) {
	b := &t.block
	across, down := t.units(plane)
	return t.aboveNonzero[plane][across*b.column:][:across*b.width], t.leftNonzero[plane][down*(b.row&7):][:down*b.height]
}

// visibleArea returns the size of the visible part of the current block in a plane, in units of 4 samples.
//
// Parameters:
//   - plane: the plane.
func (t *tile) visibleArea(plane int) (width, height int) {
	across, down := t.units(plane)
	return across * t.visibleWidth, down * t.visibleHeight
}

// transformSize returns the size of the transform in a plane.
//
// Parameters:
//   - plane: the plane.
func (b *block) transformSize(plane int) int {
	if plane > 0 {
		return b.chromaTransform
	}
	return b.transform
}

// kind returns the kind of a transform for luma.
//
// Parameters:
//   - x, y: the position of the transform block in units of 4 samples.
//   - lossless: the frame does not lose information.
func (b *block) kind(x, y int, lossless bool) int {
	if lossless || b.transform == transform32 {
		return cosineCosine
	}
	return int(transformKinds[b.mode(x, y)])
}

// mode returns the mode of the block for a transform block of luma.
//
// Parameters:
//   - x, y: the position in units of 4 samples.
func (b *block) mode(x, y int) uint8 {
	if b.isSmall() && b.transform == transform4 {
		return b.modes[2*y+x]
	}
	return b.modes[0]
}

// decodeCoefficients decodes the coefficients of the current block. It returns false if all of them are zero.
func (t *tile) decodeCoefficients() (found bool) {
	b, h := &t.block, &t.header
	inter := number(!b.intra)
	for plane := range 3 {
		above, left := t.nonzero(plane)
		width, height := t.visibleArea(plane)
		size, chroma := b.transformSize(plane), number(plane > 0)
		step := 1 << uint(size)
		reader := tokenReader{
			coder: t.coder, probabilities: &t.used.tokens[size][chroma][inter], counts: &t.counts.coefficients[size][chroma][inter],
			factors: h.segments[b.segment].factors[chroma], isLargest: size == transform32, depth: t.depth, cache: &t.cache,
		}
		n := 0
		for y := 0; y < height; y += step {
			for x := 0; x < width; x += step {
				order := &scanOrders[size][cosineCosine]
				if plane == 0 {
					order = &scanOrders[size][b.kind(x, y, h.lossless)]
				}
				// A context includes only the units in the frame.
				a, l := above[x:min(x+step, width)], left[y:min(y+step, height)]
				count := reader.read(t.coefficients[plane][16*n:][:16*step*step], order, number(hasAny(a))+number(hasAny(l)))
				setAll(a, count > 0)
				setAll(l, count > 0)
				found = found || count > 0
				t.ends[plane][n] = uint16(count)
				n += step * step
			}
		}
	}
	return found
}

// hasAny tells if one of the flags is true.
//
// Parameters:
//   - flags: the flags.
func hasAny(flags []bool) bool {
	for _, f := range flags {
		if f {
			return true
		}
	}
	return false
}

// setAll changes all flags to the same value.
//
// Parameters:
//   - flags: the flags.
//   - value: the value.
func setAll(flags []bool, value bool) {
	for i := range flags {
		flags[i] = value
	}
}

// tokenReader decodes the coefficients of transform blocks that have the same properties.
type tokenReader struct {
	coder         *vpx.Coder
	probabilities *[6][6][11]uint8
	counts        *tokenCounts
	factors       [2]int32 // For the first coefficient and the others.
	isLargest     bool     // The transform has 32x32 samples. Then the coefficients are divided by two.
	depth         int
	cache         *[32 * 32]uint8
}

// largeNumbers has the properties of the numbers that are 5 or more: the smallest number, and the probabilities of the bits
// that the coder adds to it.
var largeNumbers = [6]struct {
	base int32
	bits []uint8
}{
	{5, []uint8{159}}, {7, []uint8{165, 145}}, {11, []uint8{173, 148, 140}}, {19, []uint8{176, 155, 140, 135}},
	{35, []uint8{180, 157, 141, 134, 130}},
	{67, []uint8{255, 255, 255, 255, 254, 254, 254, 252, 249, 243, 230, 196, 177, 153, 140, 133, 130, 129}},
}

// read decodes the coefficients of one transform block. It returns the number of coefficients, up to the last one that is not
// zero.
//
// Parameters:
//   - out: the coefficients. All of them must be zero before.
//   - order: the sequence of the coefficients.
//   - context: the number of neighbors that have coefficients.
func (r *tokenReader) read(out []int32, order *scanOrder, context int) int {
	c := r.coder
	band, left := 0, order.bands[0]
	p, n := &r.probabilities[0][context], &r.counts[0][context]
	factor := r.factors[0]
	afterZero := false // The coder does not have the end of the block after a zero.
	var symbol bool
	for i := range order.steps {
		step := &order.steps[i]
		if c.Left < 15+3*7 {
			c.Fill() // This is sufficient for the subsequent four symbols.
		}
		if !afterZero {
			c.State, symbol = c.Decide(p[0])
			n.more[number(symbol)]++
			if !symbol {
				return i
			}
		}
		c.State, symbol = c.Decide(p[1])
		size := uint8(0)
		if afterZero = !symbol; afterZero {
			n.values[0]++
		} else {
			var value int32
			if c.State, symbol = c.Decide(p[2]); !symbol {
				n.values[1]++
				value, size = 1, 1
			} else {
				n.values[2]++
				value, size = r.readLarge(p)
			}
			if c.Bit(128) {
				value = -value
			}
			value *= factor
			if r.isLargest {
				value /= 2
			}
			if r.depth == 8 {
				value = int32(int16(value)) // FFmpeg stores the coefficients of these samples with 16 bits.
			}
			out[step.at] = value
		}
		r.cache[step.at&1023] = size
		if left--; left == 0 {
			band++
			if band < len(order.bands) {
				left = order.bands[band]
			} else {
				band-- // This was the last coefficient.
			}
		}
		context = int(1+r.cache[step.neighbors[0]&1023]+r.cache[step.neighbors[1]&1023]) >> 1
		p, n = &r.probabilities[band][context], &r.counts[band][context]
		factor = r.factors[1]
	}
	return len(order.steps)
}

// readLarge decodes a number that is 2 or more. It also returns the size of the number for the contexts of subsequent
// coefficients.
//
// Parameters:
//   - p: the probabilities.
func (r *tokenReader) readLarge(p *[11]uint8) (value int32, size uint8) {
	c := r.coder
	kind := 0
	switch {
	case !c.Bit(p[3]):
		if !c.Bit(p[4]) {
			return 2, 2
		}
		return 3 + int32(c.Number(p[5])), 3
	case !c.Bit(p[6]):
		kind, size = c.Number(p[7]), 4
	default:
		first := c.Number(p[8])
		kind, size = 2+2*first+c.Number(p[9+first]), 5
	}
	large := &largeNumbers[kind]
	bits := large.bits
	if kind == len(largeNumbers)-1 {
		bits = bits[12-r.depth:] // The samples with a larger depth have more bits.
	}
	for _, p := range bits {
		value = value<<1 | int32(c.Number(p))
	}
	return large.base + value, size
}
