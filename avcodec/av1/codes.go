// Codes that only AV1 has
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

// Ported to Go from libavcodec/cbs_av1.c in FFmpeg 9.1.

package av1

import (
	"math"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avcodec/cbs"
)

// uvlc codes a number with a variable size: zeros, a one, and the same number of bits as there were zeros.
//
// Parameters:
//   - c: the coder.
//   - name: the name of the element.
//   - v: the number. It is less than the largest number of 32 bits.
func uvlc(c *cbs.Coder, name string, v *int) {
	if c.Writing() {
		c.Check(name, *v, 0, math.MaxUint32-1)
		size := bits.Len32(uint32(*v) + 1)
		c.WriteBits(size-1, 0)
		c.WriteBits(size, uint32(*v)+1)
		return
	}
	start := c.Peek()
	zeros := 0
	for zeros < 32 && c.ReadBits(1, name) == 0 {
		zeros++
	}
	value := math.MaxUint32
	if zeros < 32 {
		value = 1<<zeros - 1 + int(c.ReadBits(zeros, name))
	}
	c.Trace(start, name, value)
	c.Check(name, value, 0, math.MaxUint32-1)
	*v = value
}

// leb128 codes a number that has 7 bits in each byte. The largest bit of a byte tells if more bytes follow.
//
// Parameters:
//   - c: the coder.
//   - name: the name of the element.
//   - v: the number. It has 32 bits at most.
func leb128(c *cbs.Coder, name string, v *int) {
	const more, mask = 0x80, 0x7F
	if c.Writing() {
		rest := uint32(*v)
		for ; rest > mask; rest >>= 7 {
			c.WriteBits(8, rest&mask|more)
		}
		c.WriteBits(8, rest)
		return
	}
	start := c.Peek()
	value := 0
	for shift := 0; shift < 56; shift += 7 {
		b := int(c.ReadBits(8, name))
		value |= b & mask << shift
		if b&more == 0 {
			break
		}
	}
	c.Check(name, value, 0, math.MaxUint32)
	c.Trace(start, name, value)
	*v = value
}

// nonSymmetric codes a number that is less than a limit. The small numbers have one bit less than the other numbers.
//
// Parameters:
//   - c: the coder.
//   - name: the name of the element.
//   - v: the number.
//   - count: the limit.
//   - index: the indexes, if the number is a part of an array.
func nonSymmetric(c *cbs.Coder, name string, v *int, count int, index ...int) {
	size := bits.Len(uint(count))
	small := 1<<size - count // The number of codes that have one bit less.
	if c.Writing() {
		c.Check(name, *v, 0, count-1)
		if *v < small {
			c.WriteBits(size-1, uint32(*v))
		} else {
			c.WriteBits(size, uint32(*v+small))
		}
		return
	}
	start := c.Peek()
	value := int(c.ReadBits(size-1, name))
	if value >= small {
		value = value<<1 - small + int(c.ReadBits(1, name))
	}
	c.Trace(start, name, value, index...)
	*v = value
}

// increment codes a number as ones and a zero. The largest number does not have the zero.
//
// Parameters:
//   - c: the coder.
//   - name: the name of the element.
//   - v: the number.
//   - low, high: the limits.
func increment(c *cbs.Coder, name string, v *int, low, high int) {
	if c.Writing() {
		c.Check(name, *v, low, high)
		for range *v - low {
			c.WriteBits(1, 1)
		}
		if *v < high {
			c.WriteBits(1, 0)
		}
		return
	}
	start := c.Peek()
	value := low
	for value < high && c.ReadBits(1, name) != 0 {
		value++
	}
	c.Trace(start, name, value)
	*v = value
}

// subExponential codes a number that is less than a limit. The number of bits increases with the number.
//
// Parameters:
//   - c: the coder.
//   - name: the name of the element.
//   - v: the number.
//   - count: the limit.
//   - index: the indexes.
func subExponential(c *cbs.Coder, name string, v *int, count int, index ...int) {
	const smallBits = 3 // The number of bits for the smallest numbers.
	most := bits.Len(uint(count-1)) - 1 - smallBits
	more, size, offset := 0, smallBits, 0
	if c.Writing() {
		c.Check(name, *v, 0, count-1)
		more = min(max(bits.Len(uint(*v))-smallBits, 0), most)
	}
	start := c.Peek()
	increment(c, "subexp_more_bits", &more, 0, most)
	if more > 0 {
		size = more + smallBits - 1
		offset = 1 << size
	}
	rest := *v - offset
	if more < most {
		c.U(size, "subexp_bits", &rest)
	} else {
		nonSymmetric(c, "subexp_final_bits", &rest, count-offset)
	}
	*v = rest + offset
	c.TraceValue(start, name, *v, index...)
}

// deltaQ codes the difference to a quantizer.
//
// Parameters:
//   - c: the coder.
//   - name: the name of the element.
//   - v: the difference.
func deltaQ(c *cbs.Coder, name string, v *int) {
	coded := *v != 0
	c.Flag(name+".delta_coded", &coded)
	if coded {
		c.S(1+6, name+".delta_q", v)
	} else {
		*v = 0
	}
}

// tileLog2 returns the smallest number of times that a size must be doubled to get at least a different size.
//
// Parameters:
//   - size, target: the sizes.
func tileLog2(size, target int) (count int) {
	for size<<count < target {
		count++
	}
	return count
}
