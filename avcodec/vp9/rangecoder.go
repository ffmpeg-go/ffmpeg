// Range decoder for VP9
// Copyright (C) 2006  Aurelien Jacobs <aurel@gnuage.org>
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

// Ported to Go from libavcodec/vpx_rac.c, vpx_rac.h and vp89_rac.h in FFmpeg 9.1.

package vp9

import (
	"encoding/binary"
	"math/bits"
)

// coderState is the part of [rangeCoder] that changes with each symbol. A small structure stays in the registers of the CPU.
type coderState struct {
	window uint64 // The next bits of the data. The first bit is the highest one.
	high   uint32 // The size of the current range. The next symbol multiplies it until it is 128 or more.
	left   int    // The number of bits in the window that are from the data.
}

// rangeCoder decodes symbols that have probabilities.
type rangeCoder struct {
	coderState
	data       []byte // It can continue after the end of the coder.
	next       int    // The position of the next byte for the window.
	end        int    // The coder gets zeros from this position.
	endReached int    // The number of times that the caller found the end.
}

// newRangeCoder makes a coder. It returns false if there are no data.
//
// Parameters:
//   - data: the packet from the first byte of the coder.
//   - size: the number of bytes that belong to the coder.
func newRangeCoder(data []byte, size int) (rangeCoder, bool) {
	// FFmpeg reads three bytes first, and then pairs of bytes until the end. Thus it can read more than size bytes.
	end := 3
	if size > 3 {
		end = size | 1
	}
	c := rangeCoder{coderState: coderState{high: 255}, data: data, end: end}
	c.fill()
	return c, size > 0
}

// fill puts more bits in the window. After that, the coder can decode 6 symbols or more.
func (c *rangeCoder) fill() {
	if c.next+8 > min(c.end, len(c.data)) {
		c.fillLast()
		return
	}
	c.window |= binary.BigEndian.Uint64(c.data[c.next:]) >> uint(c.left)
	count := (64 - c.left) >> 3
	c.next += count
	c.left += count << 3
}

// fillLast is fill at the end of the data.
func (c *rangeCoder) fillLast() {
	for ; c.left <= 56; c.left += 8 {
		if c.next < c.end && c.next < len(c.data) {
			c.window |= uint64(c.data[c.next]) << uint(56-c.left)
		}
		c.next++
	}
}

// decide decodes one symbol. The window must have 15 bits or more.
//
// Parameters:
//   - probability: the probability of the symbol 0, in units of 1/256.
//
// The result is the new state and the symbol.
func (s coderState) decide(probability uint8) (coderState, bool) {
	shift := bits.LeadingZeros8(uint8(s.high))
	s.high <<= shift & 7
	s.window <<= shift & 7
	s.left -= shift
	low := 1 + ((s.high-1)*uint32(probability))>>8
	if limit := uint64(low) << 56; s.window >= limit {
		s.window -= limit
		s.high -= low
		return s, true
	}
	s.high = low
	return s, false
}

// bit decodes one symbol.
//
// Parameters:
//   - probability: refer to [coderState.decide].
func (c *rangeCoder) bit(probability uint8) bool {
	if c.left < 15 {
		c.fill()
	}
	var symbol bool
	c.coderState, symbol = c.decide(probability)
	return symbol
}

// number decodes one symbol as a number.
//
// Parameters:
//   - probability: refer to [coderState.decide].
func (c *rangeCoder) number(probability uint8) int { return number(c.bit(probability)) }

// number returns 1 for true and 0 for false.
//
// Parameters:
//   - v: the value.
func number(v bool) int {
	if v {
		return 1
	}
	return 0
}

// bits decodes a number without a model.
//
// Parameters:
//   - n: the number of bits.
func (c *rangeCoder) bits(n int) (v int) {
	for range n {
		v = v<<1 | c.number(128)
	}
	return v
}

// tree decodes a value of a set.
//
// Parameters:
//   - nodes: the tree. Each node has the results for the symbols 0 and 1. A positive number is the index of the next node. Other
//     numbers are the value, with a changed sign.
//   - probabilities: the probabilities of the nodes.
func (c *rangeCoder) tree(nodes [][2]int8, probabilities []uint8) int {
	i := 0
	for {
		next := nodes[i][number(c.bit(probabilities[i]))]
		if next <= 0 {
			return int(-next)
		}
		i = int(next)
	}
}

// isExhausted tells if the caller found the end of the data many times. The state of the coder must be that after a symbol.
func (c *rangeCoder) isExhausted() bool {
	if 8*c.next-c.left >= 8*c.end-8 {
		c.endReached++
	}
	return c.endReached > 10
}
