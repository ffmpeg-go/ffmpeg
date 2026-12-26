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

// Package bitio reads and writes numbers that do not start or end at a byte.
//
// There are two orders of the bits. Most formats start with the highest bit of each byte: use [Reader] and [Writer].
// Vorbis and a few others start with the lowest bit: use [LittleReader] and [LittleWriter].
package bitio

import (
	"encoding/binary"
	"math/bits"
)

// cursor is a position in data. The two readers have it in common.
type cursor struct {
	data []byte
	pos  int // The number of bits before the next bit.
}

// Position returns the number of bits before the next bit.
func (c *cursor) Position() int { return c.pos }

// SetPosition goes to a bit.
//
// Parameters:
//   - position: the number of bits before it.
func (c *cursor) SetPosition(position int) { c.pos = max(position, 0) }

// Left returns the number of bits that remain. It is negative if the program read too many bits.
func (c *cursor) Left() int { return len(c.data)*8 - c.pos }

// Skip ignores bits.
//
// Parameters:
//   - n: the number of bits. It can be more than 32.
func (c *cursor) Skip(n int) { c.pos += n }

// Align goes to the start of the next byte, if the position is not already at the start of a byte.
func (c *cursor) Align() { c.pos = (c.pos + 7) &^ 7 }

// Rest returns the bytes that remain. It ignores the last bits of an incomplete byte.
func (c *cursor) Rest() []byte { return c.data[min((c.pos+7)>>3, len(c.data)):] }

// Reader reads bits, and starts with the highest bit of each byte. All bits after the end of the data are zero. Thus a
// decoder can examine [cursor.Left] after a group of numbers and not after each number.
type Reader struct{ cursor }

// NewReader returns a reader for data.
func NewReader(data []byte) Reader { return Reader{cursor{data, 0}} }

// Limit returns a copy of the reader that has only the next bytes. The byte at the position is the first one.
//
// Parameters:
//   - size: the number of bytes. There must be as many bytes.
func (r *Reader) Limit(size int) Reader {
	end := r.pos>>3 + size
	return Reader{cursor{r.data[:end:end], r.pos}}
}

// window returns the next bits. The first one is the highest bit of the result. At least 57 bits are correct.
func (r *Reader) window() uint64 {
	if i := r.pos >> 3; i+8 <= len(r.data) {
		return binary.BigEndian.Uint64(r.data[i:]) << (r.pos & 7)
	}
	return r.lastWindow()
}

// Window returns the next bits and does not move the position. The first one is the highest bit of the result. At least 57 bits
// are correct. With [VLC.Find], a decoder can read some small numbers from one window.
func (r *Reader) Window() uint64 { return r.window() }

// lastWindow is window for a position near the end.
func (r *Reader) lastWindow() uint64 {
	var b [8]byte
	if i := r.pos >> 3; i < len(r.data) {
		copy(b[:], r.data[i:])
	}
	return binary.BigEndian.Uint64(b[:]) << (r.pos & 7)
}

// Peek returns the next bits and does not move the position.
//
// Parameters:
//   - n: the number of bits, from 0 to 32.
func (r *Reader) Peek(n int) uint32 { return uint32(r.window() >> 32 >> (32 - uint(n))) }

// Bits reads an unsigned number.
//
// Parameters:
//   - n: the number of bits, from 0 to 32.
func (r *Reader) Bits(n int) uint32 {
	v := uint32(r.window() >> 32 >> (32 - uint(n)))
	r.pos += n
	return v
}

// Bits64 reads an unsigned number that can have more than 32 bits.
//
// Parameters:
//   - n: the number of bits, from 0 to 64.
func (r *Reader) Bits64(n int) uint64 {
	if n <= 32 {
		return uint64(r.Bits(n))
	}
	high := uint64(r.Bits(n - 32))
	return high<<32 | uint64(r.Bits(32))
}

// Signed reads a number in two's complement.
//
// Parameters:
//   - n: the number of bits, from 0 to 32.
func (r *Reader) Signed(n int) int32 {
	v := int32(int64(r.window()) >> 32 >> (32 - uint(n)))
	r.pos += n
	if n == 0 {
		return 0
	}
	return v
}

// Bit reads one bit.
func (r *Reader) Bit() uint32 {
	i := r.pos >> 3
	if i >= len(r.data) {
		r.pos++
		return 0
	}
	v := r.data[i] >> (7 - r.pos&7) & 1
	r.pos++
	return uint32(v)
}

// Flag reads one bit as a Boolean value.
func (r *Reader) Flag() bool { return r.Bit() != 0 }

// Zeros counts the zeros before the next one, and reads them and the one.
//
// Parameters:
//   - most: the largest permitted number of zeros. If there are more, the result is most+1 or more, and the position is
//     not important.
func (r *Reader) Zeros(most int) int {
	count := 0
	for {
		if n := bits.LeadingZeros64(r.window()); n < 57 {
			r.pos += n + 1
			return count + n
		}
		// A window has at least 57 correct bits.
		r.pos += 57
		if count += 57; count > most || r.Left() <= 0 {
			return max(count, most+1)
		}
	}
}

// LittleReader reads bits, and starts with the lowest bit of each byte. Refer to [Reader].
type LittleReader struct{ cursor }

// NewLittleReader returns a reader for data.
func NewLittleReader(data []byte) LittleReader { return LittleReader{cursor{data, 0}} }

// window returns the next bits. The first one is the lowest bit of the result. At least 57 bits are correct.
func (r *LittleReader) window() uint64 {
	if i := r.pos >> 3; i+8 <= len(r.data) {
		return binary.LittleEndian.Uint64(r.data[i:]) >> (r.pos & 7)
	}
	return r.lastWindow()
}

// Window returns the next bits and does not move the position. The first bit is the lowest one. At least 57 bits are correct, and the
// bits after the end of the data are zero.
func (r *LittleReader) Window() uint64 { return r.window() }

// lastWindow is window for a position near the end.
func (r *LittleReader) lastWindow() uint64 {
	var b [8]byte
	if i := r.pos >> 3; i < len(r.data) {
		copy(b[:], r.data[i:])
	}
	return binary.LittleEndian.Uint64(b[:]) >> (r.pos & 7)
}

// Peek returns the next bits and does not move the position.
//
// Parameters:
//   - n: the number of bits, from 0 to 32.
func (r *LittleReader) Peek(n int) uint32 { return uint32(r.window() & (1<<uint(n) - 1)) }

// Bits reads an unsigned number.
//
// Parameters:
//   - n: the number of bits, from 0 to 32.
func (r *LittleReader) Bits(n int) uint32 {
	v := uint32(r.window() & (1<<uint(n) - 1))
	r.pos += n
	return v
}

// Bits64 reads an unsigned number that can have more than 32 bits.
//
// Parameters:
//   - n: the number of bits, from 0 to 64.
func (r *LittleReader) Bits64(n int) uint64 {
	if n <= 32 {
		return uint64(r.Bits(n))
	}
	low := uint64(r.Bits(32))
	return low | uint64(r.Bits(n-32))<<32
}

// Flag reads one bit as a Boolean value.
func (r *LittleReader) Flag() bool { return r.Bits(1) != 0 }
