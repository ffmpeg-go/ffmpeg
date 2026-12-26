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

// Ported to Go from libavcodec/opus/rc.c in FFmpeg 9.1.

package opus

import (
	"encoding/binary"
	"math/bits"
)

const (
	symbolMask   = 1<<symbolBits - 1
	rangeShift   = 32 - symbolBits - 1
	rawWordBytes = 4 // The encoder writes the raw bits in groups of 4 bytes.
)

// rangeEncoder writes the numbers of an Opus frame. It implements coder.
type rangeEncoder struct {
	encoderState
	data [maxFrameSize + 12]byte // The usual numbers start at the first byte. The raw bits start at the last byte.
}

// encoderState contains the fields of the encoder that are necessary to go back to an earlier position.
type encoderState struct {
	rangeState
	position int // The number of complete bytes.
	last     int // The byte that can still change because of a carry, or -1.
	full     int // The number of bytes with the value 255 after it.

	rawBytes int    // The number of bytes with raw bits.
	rawCount int    // The number of bits in rawValue.
	rawValue uint32 // The raw bits that are not in data yet.
}

// reset starts a frame.
func (e *rangeEncoder) reset() {
	e.encoderState = encoderState{rangeState: rangeState{width: rangeTop, total: 33}, last: -1}
}

// putSymbol writes 8 bits, and a carry for the bytes before them.
//
// Parameters:
//   - v: the value with 9 bits.
func (e *rangeEncoder) putSymbol(v int) {
	if v == symbolMask {
		e.full++ // A later carry can change this byte.
		return
	}
	carry := v >> symbolBits
	if e.last >= 0 {
		e.data[e.position] = byte(e.last + carry)
		e.position++
	}
	for ; e.full > 0; e.full-- {
		e.data[e.position] = byte(symbolMask + carry)
		e.position++
	}
	e.last = v & symbolMask
}

// update selects a part of the range.
//
// Parameters:
//   - scale: the size of the unit of low, high and total.
//   - low, high: the limits of the part.
//   - total: the size of the full range.
func (e *rangeEncoder) update(scale, low, high, total uint32) {
	if low > 0 {
		e.value += e.width - scale*(total-low)
		e.width = scale * (high - low)
	} else {
		e.width -= scale * (total - high)
	}
	for e.width <= rangeLow {
		e.putSymbol(int(e.value >> rangeShift))
		e.value = e.value << symbolBits & (rangeTop - 1)
		e.width <<= symbolBits
		e.total += symbolBits
	}
}

// flag implements coder.
func (e *rangeEncoder) flag(value bool, bits int) bool {
	last := uint32(1)<<bits - 1 // Only the last part shows a true flag.
	if value {
		e.update(e.width>>bits, last, last+1, last+1)
	} else {
		e.update(e.width>>bits, 0, last, last+1)
	}
	return value
}

// symbol implements coder.
func (e *rangeEncoder) symbol(value int, model []uint16) int {
	low, total := uint32(0), uint32(model[0])
	if value > 0 {
		low = uint32(model[value])
	}
	e.update(e.width/total, low, uint32(model[value+1]), total)
	return value
}

// uniform implements coder.
func (e *rangeEncoder) uniform(value, size uint32) uint32 {
	// The low bits of a large number are raw bits.
	low := max(bits.Len32(size-1)-symbolBits, 0)
	total := (size-1)>>low + 1
	e.update(e.width/total, value>>low, value>>low+1, total)
	e.raw(value, low)
	return value
}

// raw implements coder.
func (e *rangeEncoder) raw(value uint32, count int) uint32 {
	e.total += count
	now := min(32-e.rawCount, count)
	e.rawValue |= value & (1<<now - 1) << e.rawCount
	if e.rawCount += now; e.rawCount == 32 {
		e.rawBytes += rawWordBytes
		binary.BigEndian.PutUint32(e.data[len(e.data)-e.rawBytes:], e.rawValue)
		e.rawCount = count - now
		e.rawValue = value >> now & (1<<e.rawCount - 1)
	}
	return value
}

// step implements coder.
func (e *rangeEncoder) step(value, half int) int {
	split := 3 * (half + 1) // The parts before this one belong to the numbers up to half.
	total := uint32(split + half)
	low, width := 3*value, 3
	if value > half {
		low, width = split+value-half-1, 1
	}
	e.update(e.width/total, uint32(low), uint32(low+width), total)
	return value
}

// triangle implements coder.
func (e *rangeEncoder) triangle(value, steps int) int {
	half, count := steps>>1+1, steps+1
	total := half * half
	low, width := value*(value+1)>>1, value+1
	if value > steps>>1 {
		low, width = total-(count-value)*(count+1-value)>>1, count-value
	}
	e.update(e.width/uint32(total), uint32(low), uint32(low+width), uint32(total))
	return value
}

// laplace writes a number with a Laplace distribution. A number that is too large for the distribution becomes smaller.
//
// Parameters:
//   - value: the number.
//   - zero: the probability of zero, in units of 1/2^15.
//   - decay: the ratio of the probabilities of two numbers, in units of 1/2^14.
//
// The result is the number in the stream.
func (e *rangeEncoder) laplace(value int, zero uint32, decay int) int {
	const total = 1 << 15
	scale := e.width / total
	if value == 0 {
		e.update(scale, 0, zero, total)
		return 0
	}
	size, isPositive := max(value, -value), uint32(0)
	if value > 0 {
		isPositive = 1
	}
	low, width, i := zero, (total-32-zero)*uint32(1<<14-decay)>>15, 1
	for ; i < size && width > 0; i++ {
		low += width<<1 + 2
		width = width * uint32(decay) >> 14
	}
	if width > 0 {
		width++
		low += width * isPositive
	} else {
		// All larger numbers have the smallest probability.
		distance := min(size-i, int((total-low-(1-isPositive))>>1)-1)
		low += isPositive + uint32(distance)<<1
		width = min(1, total-low)
		if value = distance + i; isPositive == 0 {
			value = -value
		}
	}
	e.update(scale, low, low+width, total)
	return value
}

// finish writes the complete frame. The state stays the same, so that a caller can write the same frame again.
//
// Parameters:
//   - dst: the function fills it with the frame.
func (e *rangeEncoder) finish(dst []byte) {
	defer func(state encoderState) { e.encoderState = state }(e.encoderState)

	// Find the shortest number in the range.
	count := 32 - bits.Len32(e.width)
	mask := uint32(rangeTop-1) >> count
	end := (e.value + mask) &^ mask
	if end|mask >= e.value+e.width {
		count++
		mask >>= 1
		end = (e.value + mask) &^ mask
	}
	for ; count > 0; count -= symbolBits {
		e.putSymbol(int(end >> rangeShift))
		end = end << symbolBits & (rangeTop - 1)
	}
	if e.last >= 0 || e.full > 0 {
		e.putSymbol(0)
	}

	clear(dst[copy(dst, e.data[:e.position]):])
	if e.rawBytes > 0 || e.rawCount > 0 {
		e.raw(0, 32-e.rawCount)
		// The raw bits and the other bits can have one byte in common.
		raw := e.data[len(e.data)-e.rawBytes:]
		raw = raw[max(len(raw)-len(dst), 0):]
		for i, v := range raw {
			dst[len(dst)-len(raw)+i] |= v
		}
	}
}
