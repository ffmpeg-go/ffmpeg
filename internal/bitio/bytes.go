// Byte stream reader
// Copyright (c) 2012 Aneesh Dogra (lionaneesh) <lionaneesh@gmail.com>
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

// Ported to Go from libavcodec/bytestream.h in FFmpeg 9.1.

package bitio

import "encoding/binary"

// Bytes reads numbers that start and end at a byte. If a number is not complete, the result is zero and the position goes to
// the end of the data. Thus a decoder can examine [Bytes.Left] after a group of numbers and not after each number.
type Bytes struct {
	data []byte
	pos  int
}

// NewBytes returns a reader for data.
func NewBytes(data []byte) Bytes { return Bytes{data: data} }

// Left returns the number of bytes that remain.
func (b *Bytes) Left() int { return len(b.data) - b.pos }

// Position returns the number of bytes before the next byte.
func (b *Bytes) Position() int { return b.pos }

// Seek goes to a position. A position out of the data becomes the nearest one in the data.
//
// Parameters:
//   - position: the number of bytes before it.
func (b *Bytes) Seek(position int) { b.pos = min(max(position, 0), len(b.data)) }

// Skip ignores bytes.
//
// Parameters:
//   - n: the number of bytes. It can be negative.
func (b *Bytes) Skip(n int) { b.Seek(b.pos + n) }

// Rest returns the bytes that remain.
func (b *Bytes) Rest() []byte { return b.data[b.pos:] }

// Last returns the bytes before the position.
//
// Parameters:
//   - n: the number of bytes. The result has fewer bytes if the position is near the start of the data.
func (b *Bytes) Last(n int) []byte { return b.data[max(b.pos-n, 0):b.pos] }

// Next returns the next bytes and moves the position after them. The result is shorter if there are not as many bytes.
//
// Parameters:
//   - n: the number of bytes. It must not be negative.
func (b *Bytes) Next(n int) []byte {
	start := b.pos
	b.pos += min(n, len(b.data)-start)
	return b.data[start:b.pos:b.pos]
}

// Read copies the next bytes and returns their number.
//
// Parameters:
//   - dst: the destination. Its end does not change if there are not as many bytes.
func (b *Bytes) Read(dst []byte) int { return copy(dst, b.Next(len(dst))) }

// Byte reads one byte.
func (b *Bytes) Byte() byte {
	if b.pos >= len(b.data) {
		return 0
	}
	v := b.data[b.pos]
	b.pos++
	return v
}

// PeekByte returns the next byte and does not move the position.
func (b *Bytes) PeekByte() byte {
	if b.pos >= len(b.data) {
		return 0
	}
	return b.data[b.pos]
}

// take returns the bytes of one number, or nil.
//
// Parameters:
//   - n: the number of bytes.
func (b *Bytes) take(n int) []byte {
	if len(b.data)-b.pos < n {
		b.pos = len(b.data)
		return nil
	}
	b.pos += n
	return b.data[b.pos-n : b.pos]
}

// Little16 reads a number with 16 bits. The byte with the low bits is first.
func (b *Bytes) Little16() uint16 {
	if v := b.take(2); v != nil {
		return binary.LittleEndian.Uint16(v)
	}
	return 0
}

// Little24 reads a number with 24 bits. The byte with the low bits is first.
func (b *Bytes) Little24() uint32 {
	if v := b.take(3); v != nil {
		return uint32(v[0]) | uint32(v[1])<<8 | uint32(v[2])<<16
	}
	return 0
}

// Little32 reads a number with 32 bits. The byte with the low bits is first.
func (b *Bytes) Little32() uint32 {
	if v := b.take(4); v != nil {
		return binary.LittleEndian.Uint32(v)
	}
	return 0
}

// Little64 reads a number with 64 bits. The byte with the low bits is first.
func (b *Bytes) Little64() uint64 {
	if v := b.take(8); v != nil {
		return binary.LittleEndian.Uint64(v)
	}
	return 0
}

// Big16 reads a number with 16 bits. The byte with the high bits is first.
func (b *Bytes) Big16() uint16 {
	if v := b.take(2); v != nil {
		return binary.BigEndian.Uint16(v)
	}
	return 0
}

// Big24 reads a number with 24 bits. The byte with the high bits is first.
func (b *Bytes) Big24() uint32 {
	if v := b.take(3); v != nil {
		return uint32(v[0])<<16 | uint32(v[1])<<8 | uint32(v[2])
	}
	return 0
}

// Big32 reads a number with 32 bits. The byte with the high bits is first.
func (b *Bytes) Big32() uint32 {
	if v := b.take(4); v != nil {
		return binary.BigEndian.Uint32(v)
	}
	return 0
}

// Big64 reads a number with 64 bits. The byte with the high bits is first.
func (b *Bytes) Big64() uint64 {
	if v := b.take(8); v != nil {
		return binary.BigEndian.Uint64(v)
	}
	return 0
}
