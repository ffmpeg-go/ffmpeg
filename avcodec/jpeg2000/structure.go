// The tiles, resolution levels, bands and code blocks of JPEG 2000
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

import (
	"errors"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// An area is a part of a plane. The left and upper limits are in the area, the other limits are not.
type area struct{ left, right, top, bottom int }

// width returns the number of columns.
func (a area) width() int { return a.right - a.left }

// height returns the number of rows.
func (a area) height() int { return a.bottom - a.top }

// isEmpty tells if the area has no samples.
func (a area) isEmpty() bool { return a.left == a.right || a.top == a.bottom }

// reduce returns the area after a number of divisions by two.
//
// Parameters:
//   - levels: the number of divisions.
func (a area) reduce(levels int) area {
	return area{shiftUp(a.left, levels), shiftUp(a.right, levels), shiftUp(a.top, levels), shiftUp(a.bottom, levels)}
}

// shiftUp divides a number by a power of two. The result is not less than the exact quotient.
//
// Parameters:
//   - v: the number.
//   - shift: the base-2 logarithm of the divisor.
func shiftUp(v, shift int) int { return -(-v >> shift) }

// divideUp divides a number. The result is not less than the exact quotient.
//
// Parameters:
//   - v: the number, which is not negative.
//   - divisor: the divisor.
func divideUp(v, divisor int) int { return (v + divisor - 1) / divisor }

// The types of the wavelet transform.
const (
	waveletFloat   = iota // The 9/7 transform.
	waveletInteger        // The 5/3 transform, which has no loss.
	waveletFixed          // The 9/7 transform with integers. The result is the same on all computers.
)

const (
	mostLevels = 33 // The most resolution levels of a component.
	mostBands  = 3 * mostLevels
)

// A coding has the coding parameters of a component.
type coding struct {
	isSet                   bool
	levels                  int   // The number of resolution levels.
	shown                   int   // The number of levels to decode.
	blockWidth, blockHeight uint8 // The base-2 logarithm of the size of a code block.
	wavelet                 uint8
	flags                   uint8 // Refer to hasPrecincts.
	layers                  uint8
	mixesColors             bool
	style                   uint8 // Refer to styleBypass.
	order                   uint8 // Refer to orderLRCP.
	precinctWidths          [mostLevels]uint8
	precinctHeights         [mostLevels]uint8
}

// These are the flags of a coding.
const (
	hasPrecincts    = 1 << iota // The size of the precincts is not the maximum.
	hasPacketStarts             // Packets can start with a marker.
	hasHeaderEnds               // There is a marker after the header of a packet.
)

// These are the styles of the code blocks.
const (
	styleBypass    = 1 << iota // Some passes have no arithmetic code.
	styleReset                 // Each pass starts with the initial states.
	styleTerminate             // Each pass has its own segment.
	styleCausal                // A stripe does not use the stripe below it.
	_
	styleSymbols // There is a known number after each cleanup pass.
	styleFast    // The blocks can have the coder of part 15 of the standard (high throughput).
	styleMixed   // The two types of blocks occur.
)

// A quantizer has the step sizes of the bands of a component.
type quantizer struct {
	exponents [mostBands]uint8
	mantissas [mostBands]uint16
	style     uint8
	guardBits int
}

// These are the styles of a quantizer.
const (
	stepsNone    = iota
	stepsDerived // Only the first band has a value.
	stepsAll
)

// The factors of the 9/7 transform for the values with a low and a high frequency.
const (
	lowFactor  = float32(1.230174104914001)
	highFactor = float32(0.812893066115961)
)

// step returns the size of a quantization step.
//
// Parameters:
//   - c: the coding parameters of the component.
//   - depth: the number of bits of a sample.
//   - level, band: the resolution level and the band in it.
func (q *quantizer) step(c *coding, depth, level, band int) float32 {
	if q.style > stepsAll {
		return 0
	}
	step := float32(1)
	if q.style != stepsNone {
		index := bandIndex(level) + band
		step = math.Float32frombits(uint32(depth-int(q.exponents[index])+127) << 23)
		step = float32(float64(step) * (1 + float64(float64(q.mantissas[index])/2048)))
	}
	if c.wavelet != waveletInteger {
		highRows, doubled := 0, highFactor*2
		position := band
		if level > 0 {
			position++
		}
		switch position {
		case 1, 2:
			step *= doubled
			highRows = 1
		case 3:
			step *= doubled * doubled
		}
		step = float32(float64(step) * math.Pow(float64(lowFactor), float64(2*(c.shown-level)+highRows-2)))
	}
	if step > math.MaxInt32>>15 {
		return 0
	}
	return step
}

// bandIndex returns the index of the first band of a resolution level in a [quantizer].
//
// Parameters:
//   - level: the resolution level.
func bandIndex(level int) int { return max(0, 3*level-2) }

// A codeBlock is a small part of a band. Each has its own compressed data.
type codeBlock struct {
	x, y          int // The position in the coefficients of the component.
	width, height int

	data   []byte
	length uint16
	starts []int // The position of each segment. The first segment has no entry.

	isIncluded bool
	style      uint8 // Refer to styleBypass.
	mayBeEmpty bool  // The first passes of a block for part 15 can have no data.
	passes     int
	lengthBits int
	zeroPlanes int    // The number of the highest bits that are always zero.
	fastSizes  [2]int // The number of bytes of the cleanup pass and of the refinement passes for part 15.

	newSizes    []uint16 // The number of bytes of each segment in the current packet.
	newSegments int      // The number of segments that end in the current packet.
}

// A precinct is a group of code blocks. Each packet has the data of one precinct of each band.
type precinct struct {
	layers   int // The number of layers that were read.
	included tagTree
	zeros    tagTree // The number of zero bit planes.
	blocks   []codeBlock
}

// A band has the coefficients for one direction and one resolution level.
type band struct {
	area
	step      float32
	planes    int   // The number of magnitude bits.
	position  uint8 // Bit 0 is one for high horizontal frequencies, and bit 1 for high vertical frequencies.
	precincts []precinct
}

// A level is a resolution level.
type level struct {
	area
	bands                         []band
	columns, rows                 int // The number of precincts.
	precinctWidth, precinctHeight int // The base-2 logarithm of the size of a precinct.
}

// A component is one color of a tile.
type component struct {
	area         // The samples to decode.
	full    area // The same area if all levels are decoded.
	levels  []level
	shift   int       // The additional bits of a region of interest.
	floats  []float32 // The coefficients, and then the samples, for waveletFloat.
	values  []int32   // The same for the other transforms.
	isCoded bool      // There is at least one coefficient.
}

// errSize is the error for a tile that is too large or empty.
var errSize = errors.New("the size of a component is not possible")

// build calculates the parts of a component.
//
// Parameters:
//   - c: the coding parameters.
//   - q: the quantizer.
//   - depth: the number of bits of a sample.
func (p *component) build(c *coding, q *quantizer, depth int) error {
	const largest, mostPrecincts = 1 << 15, 1 << 22 // FFmpeg permits more precincts, but no file has them.
	if c.shown <= 0 || c.wavelet > waveletFixed {
		return picture.Invalid("transform")
	}
	if avutil.CheckImageSize(p.width(), p.height()) != nil || p.width() > largest || p.height() > largest {
		return errSize
	}
	p.levels = make([]level, c.levels)
	for i := range p.levels {
		l := &p.levels[i]
		l.area = p.full.reduce(c.levels - 1 - i)
		l.precinctWidth, l.precinctHeight = int(c.precinctWidths[i]), int(c.precinctHeights[i])
		if l.left != l.right {
			l.columns = shiftUp(l.right, l.precinctWidth) - l.left>>l.precinctWidth
		}
		if l.top != l.bottom {
			l.rows = shiftUp(l.bottom, l.precinctHeight) - l.top>>l.precinctHeight
		}
		l.bands = make([]band, 3)
		if i == 0 {
			l.bands = l.bands[:1]
		}
		if l.columns*l.rows*len(l.bands) > mostPrecincts {
			return errSize
		}
		for j := range l.bands {
			b := &l.bands[j]
			b.step = q.step(c, depth, i, j)
			b.planes = int(q.exponents[bandIndex(i)+j]) + q.guardBits - 1
			p.buildBand(c, i, j)
		}
	}
	return nil
}

// buildBand calculates the parts of a band.
//
// Parameters:
//   - c: the coding parameters.
//   - levelIndex, bandNumber: the resolution level and the band in it.
func (p *component) buildBand(c *coding, levelIndex, bandNumber int) {
	l := &p.levels[levelIndex]
	b := &l.bands[bandNumber]
	left, top := 0, 0 // The position of the coefficients after the ones with a lower resolution.
	precinctWidth, precinctHeight := l.precinctWidth, l.precinctHeight
	b.area = l.area
	if levelIndex > 0 {
		b.position = uint8(bandNumber + 1)
		precinctWidth, precinctHeight = precinctWidth-1, precinctHeight-1
		// The highest offset does not have 32 bits, and thus it has no effect.
		divisions := c.levels - levelIndex
		offset := int(int32(1 << (divisions - 1)))
		offsetX, offsetY := offset*int(b.position&1), offset*int(b.position>>1)
		full := p.full
		b.area = area{full.left - offsetX, full.right - offsetX, full.top - offsetY, full.bottom - offsetY}.reduce(divisions)
		lower := p.levels[levelIndex-1].area
		left, top = lower.width()*int(b.position&1), lower.height()*int(b.position>>1)
	}
	blockWidth, blockHeight := min(int(c.blockWidth), precinctWidth), min(int(c.blockHeight), precinctHeight)
	b.precincts = make([]precinct, l.columns*l.rows)
	for i := range b.precincts {
		// Calculate the part of the band in the precinct.
		x := (l.left>>l.precinctWidth + i%l.columns) << precinctWidth
		y := (l.top>>l.precinctHeight + i/l.columns) << precinctHeight
		inside := area{max(x, b.left), min(x+1<<precinctWidth, b.right), max(y, b.top), min(y+1<<precinctHeight, b.bottom)}
		firstX, firstY := inside.left>>blockWidth, inside.top>>blockHeight
		columns := max(0, shiftUp(inside.right, blockWidth)-firstX)
		rows := max(0, shiftUp(inside.bottom, blockHeight)-firstY)

		blocks := make([]codeBlock, columns*rows)
		b.precincts[i] = precinct{included: newTagTree(columns, rows), zeros: newTagTree(columns, rows), blocks: blocks}
		for j := range blocks {
			x, y := (firstX+j%columns)<<blockWidth, (firstY+j/columns)<<blockHeight
			startX, startY := max(x, inside.left), max(y, inside.top)
			blocks[j] = codeBlock{
				x: startX - b.left + left, y: startY - b.top + top, lengthBits: 3,
				width: min(x+1<<blockWidth, inside.right) - startX, height: min(y+1<<blockHeight, inside.bottom) - startY,
			}
		}
	}
}
