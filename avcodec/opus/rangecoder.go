// Opus range coder
// Copyright (c) 2012 Andrew D'Addesio
// Copyright (c) 2013-2014 Mozilla Corporation
// Copyright (c) 2017 Rostislav Pehlivanov <atomnuker@gmail.com>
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

// Ported to Go from libavcodec/opus/rc.c and libavcodec/opus/rc.h in FFmpeg 9.1.

package opus

import (
	"math"
	"math/bits"
)

const (
	symbolBits = 8                      // The range coder reads and writes bytes.
	rangeTop   = 1 << 31                // The largest range.
	rangeLow   = rangeTop >> symbolBits // The coder extends a range that is not larger.
)

// coder reads or writes the numbers of a CELT frame. The encoder and the decoder have the same order of these numbers. Thus
// they use the same functions, with their own implementation of this interface.
//
// Each method that gets a value returns the number in the stream. The encoder writes the value and returns it. The decoder
// ignores the value.
type coder interface {
	tell() int         // The number of bits up to now.
	tellFraction() int // The same number in units of 1/8 bit.

	// flag is for a flag that is true with the probability 1/2^bits.
	flag(value bool, bits int) bool
	// symbol is for a number with a model. Refer to silkModelRepeats40.
	symbol(value int, model []uint16) int
	// uniform is for a number from 0 to size-1. All numbers have the same probability.
	uniform(value, size uint32) uint32
	// raw is for bits from the end of the frame.
	raw(value uint32, count int) uint32
	// step is for a number from 0 to 2*half. The numbers up to half have a probability that is 3 times larger.
	step(value, half int) int
	// triangle is for a number from 0 to steps. The probability is large in the middle.
	triangle(value, steps int) int
}

// rangeState contains the fields that the encoder and the decoder have in common.
type rangeState struct {
	width uint32 // The size of the range.
	value uint32
	total int // The number of bits that the coder used, and those that it has in its fields.
}

// tell implements coder.
func (s *rangeState) tell() int { return s.total - bits.Len32(s.width) }

// tellFraction implements coder.
func (s *rangeState) tellFraction() int {
	// Each step doubles the logarithm of the width, and it gives one more bit.
	logarithm := bits.Len32(s.width)
	width := s.width >> (logarithm - 16)
	for range 3 {
		width = width * width >> 15
		bit := width >> 16
		logarithm = logarithm<<1 | int(bit)
		width >>= bit
	}
	return s.total<<3 - logarithm
}

// rangeDecoder reads the numbers in an Opus frame. The usual numbers come from the start of the frame, and the raw bits come
// from its end.
type rangeDecoder struct {
	rangeState
	data     []byte // The bytes from the start of the frame. The bytes after the frame can also be part of it.
	position int    // The number of bits that the decoder used from the start.
	limit    int    // The largest value of position. It is one byte after the frame.

	end      int    // The position of the raw bits.
	rawBytes int    // The number of bytes that can contain raw bits.
	rawCount uint32 // The number of bits in rawValue.
	rawValue uint32
}

// newRangeDecoder starts to read a frame.
//
// Parameters:
//   - data: the bytes from the start of the frame. As in FFmpeg, the decoder can read a few bytes after the frame.
//   - size: the number of bytes in the frame.
func newRangeDecoder(data []byte, size int) rangeDecoder {
	d := rangeDecoder{data: data, limit: size*8 + 8}
	d.width, d.total = 128, 9
	d.value = 127 - d.byte()>>1
	d.position = min(7, d.limit)
	d.normalize()
	return d
}

// startRaw selects the bytes for the raw bits.
//
// Parameters:
//   - size: the number of bytes in the frame.
func (d *rangeDecoder) startRaw(size int) {
	d.end, d.rawBytes, d.rawCount, d.rawValue = size, size, 0, 0
}

// byte returns the 8 bits at the position.
func (d *rangeDecoder) byte() uint32 {
	index, pair := d.position>>3, uint32(0)
	if index+1 < len(d.data) {
		pair = uint32(d.data[index])<<8 | uint32(d.data[index+1])
	} else if index < len(d.data) {
		pair = uint32(d.data[index]) << 8
	}
	return pair << (d.position & 7) >> 8 & 0xFF
}

// normalize reads bytes until the range is large.
func (d *rangeDecoder) normalize() {
	for d.width <= rangeLow {
		d.value = (d.value<<symbolBits | d.byte() ^ 0xFF) & (rangeTop - 1)
		d.position = min(d.position+symbolBits, d.limit)
		d.width <<= symbolBits
		d.total += symbolBits
	}
}

// find divides the range into parts, and returns the part that contains the value.
//
// Parameters:
//   - total: the number of parts.
//
// The results are the size of a part and the number of the part.
func (d *rangeDecoder) find(total uint32) (scale, part uint32) {
	scale = d.width / total
	return scale, total - min(d.value/scale+1, total)
}

// update selects a part of the range.
//
// Parameters:
//   - scale: the size of the unit of low, high and total.
//   - low, high: the limits of the part.
//   - total: the size of the full range.
func (d *rangeDecoder) update(scale, low, high, total uint32) {
	d.value -= scale * (total - high)
	if low > 0 {
		d.width = scale * (high - low)
	} else {
		d.width -= scale * (total - high)
	}
	d.normalize()
}

// symbol implements coder.
func (d *rangeDecoder) symbol(_ int, model []uint16) int {
	total := uint32(model[0])
	scale, part := d.find(total)
	k := 1
	for uint32(model[k]) <= part {
		k++
	}
	low := uint32(0)
	if k > 1 {
		low = uint32(model[k-1])
	}
	d.update(scale, low, uint32(model[k]), total)
	return k - 1
}

// flag implements coder.
func (d *rangeDecoder) flag(_ bool, bits int) bool {
	scale := d.width >> bits
	isSet := d.value < scale
	if isSet {
		d.width = scale
	} else {
		d.value -= scale
		d.width -= scale
	}
	d.normalize()
	return isSet
}

// raw implements coder.
func (d *rangeDecoder) raw(_ uint32, count int) uint32 {
	for d.rawBytes > 0 && d.rawCount < uint32(count) {
		d.end--
		d.rawBytes--
		d.rawValue |= uint32(d.data[d.end]) << d.rawCount
		d.rawCount += 8
	}
	value := d.rawValue & (1<<count - 1)
	d.rawValue >>= count
	d.rawCount -= uint32(count)
	d.total += count
	return value
}

// uniform implements coder.
func (d *rangeDecoder) uniform(_, size uint32) uint32 {
	// The low bits of a large number are raw bits.
	low := max(bits.Len32(size-1)-symbolBits, 0)
	total := (size-1)>>low + 1
	scale, k := d.find(total)
	d.update(scale, k, k+1, total)
	if low == 0 {
		return k
	}
	return min(k<<low|d.raw(0, low), size-1)
}

// step implements coder.
func (d *rangeDecoder) step(_, half int) int {
	split := uint32(half+1) * 3 // The parts before this one belong to the numbers up to half.
	total := split + uint32(half)
	scale, part := d.find(total)
	if part < split {
		k := part / 3
		d.update(scale, 3*k, 3*k+3, total)
		return int(k)
	}
	d.update(scale, part, part+1, total)
	return int(part-split) + half + 1
}

// triangle implements coder.
func (d *rangeDecoder) triangle(_, steps int) int {
	half, count := uint32(steps>>1+1), uint32(steps+1)
	total := half * half
	scale, part := d.find(total)
	var k, low, width uint32
	if part < total>>1 {
		k = (squareRoot(8*part+1) - 1) >> 1
		low, width = k*(k+1)>>1, k+1
	} else {
		k = (2*count - squareRoot(8*(total-part-1)+1)) >> 1
		low, width = total-(count-k)*(count+1-k)>>1, count-k
	}
	d.update(scale, low, low+width, total)
	return int(k)
}

// laplace reads a number with a Laplace distribution.
//
// Parameters:
//   - zero: the probability of zero, in units of 1/2^15.
//   - decay: the ratio of the probabilities of two numbers, in units of 1/2^14.
func (d *rangeDecoder) laplace(zero uint32, decay int) int {
	const total = 1 << 15
	scale, part := d.find(total)
	value, low, width := 0, uint32(0), zero
	if part >= width {
		value++
		low = width
		width = 1 + (total-32-width)*uint32(1<<14-decay)>>15
		for width > 1 && part >= low+2*width {
			value++
			width *= 2
			low += width
			width = (width-2)*uint32(decay)>>15 + 1
		}
		if width <= 1 {
			// All larger numbers have the smallest probability.
			distance := (part - low) >> 1
			value += int(distance)
			low += 2 * distance
		}
		if part < low+width {
			value = -value
		} else {
			low += width
		}
	}
	d.update(scale, low, min(low+width, total), total)
	return value
}

// squareRoot returns the square root of a small number without its fraction.
//
// Parameters:
//   - v: the number. It is smaller than 2^24.
func squareRoot(v uint32) uint32 { return uint32(math.Sqrt(float64(v))) }
