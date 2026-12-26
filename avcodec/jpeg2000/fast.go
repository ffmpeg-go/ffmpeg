// The code blocks of part 15 of JPEG 2000 (high throughput)
// Copyright (c) 2022 Caleb Etemesi <etemesicaleb@gmail.com>
// Copyright 2019 - 2021, Osamu Watanabe
// 3. Neither the name of the copyright holder nor the names of its contributors
// THIS SOFTWARE IS PROVIDED BY THE COPYRIGHT HOLDERS AND CONTRIBUTORS “AS IS” AND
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

// Ported to Go from libavcodec/jpeg2000htdec.c in FFmpeg 9.1.

package jpeg2000

import (
	_ "embed" // The code tables are in a file.
	"encoding/binary"
	"math/bits"
	"sync"
)

// quadCodeData has the values of quadCodes.
//
//go:embed quads.bin
var quadCodeData []byte

// quadCodes returns the tables of the codes for a quad. The first table is for the first row, and the second table is for the
// other rows. The index has seven bits from the data and then the context. A value has these parts, from the lowest bit:
//
//   - 1 bit that is one if the size of the magnitudes follows;
//   - 3 bits for the length of the code;
//   - 4 bits that tell which coefficients are not zero;
//   - 4 bits that tell which magnitudes have one bit less in the data;
//   - 4 bits for the values of these highest bits.
var quadCodes = sync.OnceValue(func() *[2][1024]uint16 {
	t := new([2][1024]uint16)
	for i := range t {
		for j := range t[i] {
			t[i][j] = binary.LittleEndian.Uint16(quadCodeData[2*(i*len(t[i])+j):])
		}
	}
	return t
})

// byteAt returns a byte of the data. After the end of the data, all bits are one.
//
// Parameters:
//   - data: the data.
//   - i: the index of the byte.
func byteAt(data []byte, i int) uint8 {
	if uint(i) < uint(len(data)) {
		return data[i]
	}
	return 0xFF
}

// A forwardReader reads bits from the start of the data. The first bit is the lowest one of a byte. After a byte with the value
// 0xFF, the next byte has only seven bits.
type forwardReader struct {
	data   []byte
	at     int
	last   uint8
	buffer uint64
	left   int // The number of bits in buffer.
}

// read reads bits.
//
// Parameters:
//   - count: the number of bits, which is 31 or less.
func (r *forwardReader) read(count int) uint32 {
	for r.left < 32 {
		size, v := 8, uint8(0xFF)
		if r.last == 0xFF {
			size = 7
		}
		if r.at < len(r.data) {
			v = r.data[r.at]
			r.at, r.last = r.at+1, v
		}
		r.buffer |= uint64(v) << r.left
		r.left += size
	}
	v := uint32(r.buffer) & (1<<count - 1)
	r.buffer >>= count
	r.left -= count
	return v
}

// A backwardReader reads bits from the end of the data. If the last seven bits of a byte are one and the byte after it is more
// than 0x8F, the byte has only these seven bits.
type backwardReader struct {
	data   []byte
	at     int
	buffer uint64
	left   int // The number of bits in buffer.
}

// fill makes sure that there are 32 or more bits in the buffer. Before the start of the data, the first byte occurs again and
// again, as in FFmpeg.
func (r *backwardReader) fill() {
	if r.left >= 32 {
		return
	}
	v := uint64(0) // The highest byte is the first one of the data.
	for i := r.at - 3; i <= r.at; i++ {
		v <<= 8
		if i >= 0 {
			v |= uint64(byteAt(r.data, i))
		}
	}
	v = v<<8 | uint64(byteAt(r.data, r.at+1))
	r.at -= 4
	if r.at < -1 {
		r.at = 0
	}
	size := 32
	for shift := 24; shift >= 0; shift -= 8 {
		if v>>shift&0x7FFF > 0x7F8F {
			// Remove bit 7 of the byte before the one that is more than 0x8F.
			low := uint64(1)<<(shift+15) - 1
			v = v&low | v>>1&^low
			size--
		}
	}
	r.buffer |= v >> 8 << r.left
	r.left += size
}

// read reads bits.
//
// Parameters:
//   - count: the number of bits.
func (r *backwardReader) read(count int) uint32 {
	if r.left < count {
		r.fill()
	}
	v := uint32(r.buffer) & (1<<count - 1)
	r.buffer >>= count
	r.left -= count
	return v
}

// size reads a number for the size of the magnitudes in a quad, but only the first part.
func (r *backwardReader) sizePrefix() int {
	switch v := r.buffer & 7; {
	case v&1 != 0:
		r.read(1)
		return 1
	case v&2 != 0:
		r.read(2)
		return 2
	default:
		r.read(3)
		return 5 - int(v>>1)
	}
}

// sizeSuffix reads the second part of a size.
//
// Parameters:
//   - prefix: the first part.
func (r *backwardReader) sizeSuffix(prefix int) int {
	switch {
	case prefix < 3:
		return 0
	case prefix == 3:
		return int(r.read(1))
	default:
		return int(r.read(5))
	}
}

// sizeExtension reads the third part of a size.
//
// Parameters:
//   - suffix: the second part.
func (r *backwardReader) sizeExtension(suffix int) int {
	const least = 28
	if suffix < least {
		return 0
	}
	return 4 * int(r.read(4))
}

// size reads all parts of a size after the first one.
//
// Parameters:
//   - prefix: the first part.
func (r *backwardReader) size(prefix int) int {
	suffix := r.sizeSuffix(prefix)
	return prefix + suffix + r.sizeExtension(suffix)
}

// sizes reads the sizes for two quads. Their parts alternate.
func (r *backwardReader) sizes() (first, second int) {
	first = r.sizePrefix()
	second = r.sizePrefix()
	return r.sizesAfter(first, second)
}

// sizesAfter reads the parts of two sizes after the first parts.
//
// Parameters:
//   - first, second: the first parts.
func (r *backwardReader) sizesAfter(first, second int) (int, int) {
	suffix := r.sizeSuffix(first)
	other := r.sizeSuffix(second)
	first += suffix + r.sizeExtension(suffix)
	second += other + r.sizeExtension(other)
	return first, second
}

// A runReader reads the adaptive code for the runs of events. It gives one bit for each event.
type runReader struct {
	data   []byte
	at     int
	value  uint8
	left   int // The number of bits in value.
	state  int
	run    int
	hasOne bool // The run ends with a one.
}

// runSizes is the base-2 logarithm of the length of a run for each state.
var runSizes = [13]uint8{0, 0, 0, 1, 1, 1, 2, 2, 2, 3, 3, 4, 5}

// bit reads a bit of the data. The first bit is the highest one of a byte.
func (r *runReader) bit() int {
	if r.left == 0 {
		r.left = 8
		if r.value == 0xFF {
			r.left = 7
		}
		r.value = byteAt(r.data, r.at)
		r.at++
	}
	r.left--
	return int(r.value >> r.left & 1)
}

// next returns the next event.
func (r *runReader) next() bool {
	if r.run == 0 && !r.hasOne {
		size := runSizes[r.state]
		if r.bit() != 0 {
			r.run = 1 << size
			r.state = min(r.state+1, len(runSizes)-1)
		} else {
			for range size {
				r.run = 2*r.run + r.bit()
			}
			r.state = max(r.state-1, 0)
			r.hasOne = true
		}
	}
	if r.run > 0 {
		r.run--
		return false
	}
	r.hasOne = false
	return true
}

// A quad has the properties of a group of 2x2 coefficients that the next row of quads uses. The first two coefficients are those
// of the left column.
type quad struct {
	used       uint8 // One bit for each coefficient that is not zero.
	lowerLeft  uint8 // The number of bits of the second coefficient.
	lowerRight uint8 // The number of bits of the last coefficient.
}

const (
	mostQuads  = 1024/2 + 2                   // The quads in a row, with one more on each side.
	mostStates = blockSize + 4*(1024+4) + 4*4 // The states of a block, with a border.
)

// These are the states of a coefficient.
const (
	stateUsed  = 1 << iota // The cleanup pass gave a value.
	stateFound             // The significance pass gave a value.
)

// A fastDecoder decodes the code blocks of part 15.
type fastDecoder struct {
	values   forwardReader  // The magnitudes and signs.
	codes    backwardReader // The codes for the quads.
	runs     runReader      // The runs of quads that have only zeros.
	rows     [2][mostQuads]quad
	states   [mostStates]uint8 // There is one unused row and column at the start.
	stride   int               // The distance between the rows of states.
	bit      int               // The lowest bit of the cleanup pass.
	mostBits int
}

// decodeFast is decode for the blocks of part 15.
//
// Parameters:
//   - b: the block.
//   - planes: the number of magnitude bits in the band.
//   - shift: the additional bits of a region of interest.
//
// The result is false if the block has no coefficients. After an error, all coefficients are zero.
func (d *blockDecoder) decodeFast(b *codeBlock, planes, shift int) bool {
	if b.passes == 0 {
		return false
	}
	d.width, d.height, d.isCausal = b.width, b.height, b.style&styleCausal != 0
	coefficients := d.coefficients[:d.width*d.height]
	clear(coefficients)
	// The blocks can have empty groups of three passes at the start.
	passes := (b.passes-1)%3 + 1
	skipped := int(uint8(b.zeroPlanes + b.passes/3 - 1 + min(b.passes%3, 1)))
	f := &d.fast
	f.bit = 30 - skipped
	f.mostBits = skipped + 1
	size, more := b.fastSizes[0], b.fastSizes[1]
	if size < 2 || size+more != int(b.length) || f.bit < 2 || f.bit > 30 {
		return true
	}
	data := b.data[:size]
	codesSize := int(data[size-1])<<4 + int(data[size-2]&0x0F)
	if codesSize < 2 || codesSize > min(size, 4079) {
		return true
	}
	data[size-1] = 0xFF
	data[size-2] |= 0x0F
	valuesSize := size - codesSize
	f.values = forwardReader{data: data[:valuesSize]}
	f.runs = runReader{data: data, at: valuesSize}
	f.codes = backwardReader{data: data[valuesSize:], at: codesSize - 2}
	f.codes.fill()
	f.codes.read(4)
	f.stride = d.width + 4
	clear(f.states[:f.stride*(d.height+4)])

	if !d.cleanUpFast() {
		clear(coefficients)
		return true
	}
	rest := b.data[size:b.length]
	if passes > 1 {
		d.findSignificantFast(rest)
	}
	if passes > 2 {
		d.refineFast(rest)
	}
	if shift != 0 {
		background := uint32(1)<<(31-planes) - 1 // The bits below the ones of the band.
		for i, v := range coefficients {
			if magnitude := v &^ signBit; magnitude&^background == 0 {
				if bits.Len32(magnitude|1) >= shift || magnitude > (1<<31-1)>>shift {
					clear(coefficients[i:]) // There are too many bits.
					break
				}
				coefficients[i] = magnitude<<shift | v&signBit
			}
		}
	}
	return true
}

// cleanUpFast decodes the cleanup pass. The result is false after an error.
func (d *blockDecoder) cleanUpFast() bool {
	f := &d.fast
	columns, rows := (d.width+1)/2, (d.height+1)/2
	clear(f.rows[0][:columns+2])
	clear(f.rows[1][:columns+2])
	codes := &quadCodes()[0]
	for y := range rows {
		above, current := &f.rows[y&1^1], &f.rows[y&1]
		if y > 0 {
			codes = &quadCodes()[1]
		}
		for x := 0; x < columns; x += 2 {
			count := min(2, columns-x)
			var v [2]uint16
			for i := range count {
				at := x + i + 1 // There is one unused quad at the start.
				left := current[at-1].used
				context := uint16(left>>2&1 | left>>3)
				if y == 0 {
					context = uint16(left&1 | left>>1&1 | left>>2<<1)
				} else {
					context = context<<1 | uint16(above[at].used>>1&1|above[at-1].used>>3) |
						uint16(above[at].used>>3|above[at+1].used>>1&1)<<2
				}
				if context != 0 || f.runs.next() {
					f.codes.fill()
					v[i] = codes[context<<7|uint16(f.codes.buffer&0x7F)]
					f.codes.read(int(v[i] >> 1 & 7))
				}
				current[at] = quad{used: uint8(v[i] >> 4 & 0xF)}
			}
			sizes := f.readSizes(v[0]&1 != 0, v[1]&1 != 0, y == 0)
			for i := range count {
				at := x + i + 1
				size := sizes[i] + 1
				if used := current[at].used; used&(used-1) != 0 {
					// The quads above it give the usual size.
					most := max(above[at].lowerLeft, above[at].lowerRight, above[at-1].lowerRight, above[at+1].lowerLeft)
					size = sizes[i] + max(1, int(most)-1)
				}
				if size > f.mostBits {
					return false
				}
				d.readQuad(&current[at], x+i, y, size, v[i])
			}
		}
	}
	return true
}

// readSizes reads the size of the magnitudes in two quads.
//
// Parameters:
//   - hasFirst, hasSecond: true if the data has the size of the quad.
//   - isFirstRow: true for the quads in the first row.
func (f *fastDecoder) readSizes(hasFirst, hasSecond, isFirstRow bool) (sizes [2]int) {
	r := &f.codes
	r.fill()
	switch {
	case hasFirst && hasSecond && isFirstRow:
		if f.runs.next() {
			sizes[0], sizes[1] = r.sizes()
			sizes[0], sizes[1] = sizes[0]+2, sizes[1]+2
			break
		}
		first := r.sizePrefix()
		if first > 2 {
			sizes[1] = int(r.read(1)) + 1
			sizes[0] = r.size(first)
			break
		}
		sizes[0], sizes[1] = r.sizesAfter(first, r.sizePrefix())
	case hasFirst && hasSecond:
		sizes[0], sizes[1] = r.sizes()
	case hasFirst:
		sizes[0] = r.size(r.sizePrefix())
	case hasSecond:
		sizes[1] = r.size(r.sizePrefix())
	}
	return sizes
}

// readQuad reads the coefficients of a quad.
//
// Parameters:
//   - q: the quad.
//   - x, y: the position of the quad.
//   - size: the number of bits of the coefficients that are not zero.
//   - code: the value from quadCodes.
func (d *blockDecoder) readQuad(q *quad, x, y, size int, code uint16) {
	f := &d.fast
	for i := range 4 {
		used := int(q.used >> i & 1)
		count := used*size - int(code>>(8+i)&1)
		column, row := 2*x+i>>1, 2*y+i&1
		isOutside := column >= d.width || row >= d.height
		// FFmpeg keeps the state of the last coefficient if a part of its quad is in the block.
		if !isOutside || i == 3 && (column < d.width || row < d.height) {
			f.states[(row+1)*f.stride+column+1] = uint8(used)
		}
		if count == 0 {
			continue
		}
		v := int32(0)
		if count > 0 {
			v = int32(f.values.read(count)) + int32(code>>(12+i)&1)<<count
		}
		switch length := uint8(bits.Len32(uint32(v | 1))); i {
		case 1:
			q.lowerLeft = length
		case 3:
			q.lowerRight = length
		}
		if !isOutside {
			// The half of the lowest bit is the middle of the interval.
			d.coefficients[row*d.width+column] = uint32(v>>1+1)<<f.bit | 1<<(f.bit-1) | uint32(v&1)<<31
		}
	}
}

// findSignificantFast decodes the significance pass, which finds coefficients around the ones that are not zero.
//
// Parameters:
//   - data: the data of the passes after the cleanup pass.
func (d *blockDecoder) findSignificantFast(data []byte) {
	const side = 4
	f := &d.fast
	r := lowBits{data: data}
	value := uint32(3) << (f.bit - 2)
	for top := 0; top < d.height; top += side {
		bottom := min(top+side, d.height)
		for left := 0; left < d.width; left += side {
			right := min(left+side, d.width)
			// A bit of found tells that the coefficient is new.
			found := uint16(0)
			for x := left; x < right; x++ {
				for y := top; y < bottom; y++ {
					at := (y+1)*f.stride + x + 1
					if f.states[at]&stateUsed != 0 {
						continue
					}
					above, middle := f.states[at-f.stride-1:][:3], f.states[at-1:][:3]
					around := above[0] | above[1] | above[2] | middle[0] | middle[2]
					if !d.isCausal || y != bottom-1 {
						below := f.states[at+f.stride-1:][:3]
						around |= below[0] | below[1] | below[2]
					}
					if around != 0 && r.bit() != 0 {
						f.states[at] |= stateFound
						found |= 1 << ((x-left)*side + y - top)
						d.coefficients[y*d.width+x] |= value
					}
				}
			}
			// The signs follow after each group of 4x4 coefficients.
			for ; found != 0; found &= found - 1 {
				i := bits.TrailingZeros16(found)
				d.coefficients[(top+i%side)*d.width+left+i/side] |= r.bit() << 31
			}
		}
	}
}

// lowBits reads bits from the start of the data as a [forwardReader], but all bits after the end are zero.
type lowBits struct {
	data  []byte
	at    int
	value uint8
	last  uint8
	left  int // The number of bits in value.
}

// bit reads a bit.
func (r *lowBits) bit() uint32 {
	if r.left == 0 {
		r.left = 8
		if r.last == 0xFF {
			r.left = 7
		}
		r.value = 0
		if r.at < len(r.data) {
			r.value = r.data[r.at]
			r.at++
		}
		r.last = r.value
	}
	v := uint32(r.value & 1)
	r.value >>= 1
	r.left--
	return v
}

// refineFast decodes the refinement pass, which reads one more bit of each coefficient from the cleanup pass.
//
// Parameters:
//   - data: the data of the passes after the cleanup pass. The significance pass and this pass use the same data, but this pass
//     starts at the end.
func (d *blockDecoder) refineFast(data []byte) {
	f := &d.fast
	r := backwardReader{data: data, at: len(data) - 1}
	bit := f.bit - 1
	for top := 0; top < d.height; top += stripeRows {
		for x := range d.width {
			for y := top; y < min(top+stripeRows, d.height); y++ {
				if f.states[(y+1)*f.stride+x+1]&stateUsed == 0 {
					continue
				}
				c := &d.coefficients[y*d.width+x]
				*c = *c&((^uint32(1)|r.read(1))<<bit) | 1<<(bit-1)
			}
		}
	}
}
