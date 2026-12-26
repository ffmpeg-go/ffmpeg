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

package bitio

import "encoding/binary"

// pending holds the bits that do not fill eight bytes yet. The two writers have it in common.
type pending struct {
	data  []byte
	bits  uint64
	count int // The number of bits, from 0 to 63.
}

// Len returns the number of bits that the program wrote.
func (p *pending) Len() int { return len(p.data)*8 + p.count }

// Writer writes bits, and starts with the highest bit of each byte. The zero value is ready to use.
type Writer struct{ pending }

// NewWriter returns a writer that uses the memory of a buffer. If the buffer is too small, the writer gets new memory.
//
// Parameters:
//   - buffer: the memory. The writer ignores its contents.
func NewWriter(buffer []byte) Writer { return Writer{pending{data: buffer[:0]}} }

// Bits writes the lowest bits of a number.
//
// Parameters:
//   - n: the number of bits, from 0 to 32.
//   - v: the number. It can have more bits, and it can be negative. The writer ignores the other bits.
func (w *Writer) Bits(n int, v uint32) {
	value := uint64(v) & (1<<uint(n) - 1)
	free := 64 - w.count
	if n < free {
		w.bits = w.bits<<uint(n) | value
		w.count += n
		return
	}
	n -= free
	w.data = binary.BigEndian.AppendUint64(w.data, w.bits<<uint(free)|value>>uint(n))
	w.bits, w.count = value, n
}

// Bits64 writes the lowest bits of a number that can have more than 32 bits.
//
// Parameters:
//   - n: the number of bits, from 0 to 64.
//   - v: the number.
func (w *Writer) Bits64(n int, v uint64) {
	if n > 32 {
		w.Bits(n-32, uint32(v>>32))
		n = 32
	}
	w.Bits(n, uint32(v))
}

// Flag writes one bit.
func (w *Writer) Flag(v bool) {
	if v {
		w.Bits(1, 1)
	} else {
		w.Bits(1, 0)
	}
}

// Align writes zeros until the position is at the start of a byte.
func (w *Writer) Align() { w.Bits(-w.count&7, 0) }

// Bytes aligns the writer and returns all bytes. The result is valid until the next call of a method.
func (w *Writer) Bytes() []byte {
	w.Align()
	for w.count > 0 {
		w.count -= 8
		w.data = append(w.data, byte(w.bits>>uint(w.count)))
	}
	return w.data
}

// Append writes complete bytes.
//
// Parameters:
//   - data: the bytes.
func (w *Writer) Append(data []byte) {
	if w.count&7 == 0 {
		w.data = append(w.Bytes(), data...)
		return
	}
	for _, b := range data {
		w.Bits(8, uint32(b))
	}
}

// Join writes all bits of a different writer. That writer does not change.
//
// Parameters:
//   - source: the different writer.
func (w *Writer) Join(source *Writer) {
	data := source.data
	for ; len(data) >= 8; data = data[8:] {
		w.Bits64(64, binary.BigEndian.Uint64(data))
	}
	for _, b := range data {
		w.Bits(8, uint32(b))
	}
	w.Bits64(source.count, source.bits)
}

// Truncate removes all bits after a position.
//
// Parameters:
//   - size: the number of bytes that stay. The writer must have that number of bytes.
func (w *Writer) Truncate(size int) {
	w.data = w.Bytes()[:size]
	w.bits, w.count = 0, 0
}

// LittleWriter writes bits, and starts with the lowest bit of each byte. The zero value is ready to use.
type LittleWriter struct{ pending }

// NewLittleWriter returns a writer that uses the memory of a buffer. Refer to [NewWriter].
func NewLittleWriter(buffer []byte) LittleWriter { return LittleWriter{pending{data: buffer[:0]}} }

// Bits writes the lowest bits of a number. Refer to [Writer.Bits].
func (w *LittleWriter) Bits(n int, v uint32) {
	value := uint64(v) & (1<<uint(n) - 1)
	w.bits |= value << uint(w.count)
	free := 64 - w.count
	if n < free {
		w.count += n
		return
	}
	w.data = binary.LittleEndian.AppendUint64(w.data, w.bits)
	w.bits, w.count = value>>uint(free), n-free
}

// Align writes zeros until the position is at the start of a byte.
func (w *LittleWriter) Align() { w.Bits(-w.count&7, 0) }

// Bytes aligns the writer and returns all bytes. The result is valid until the next call of a method.
func (w *LittleWriter) Bytes() []byte {
	w.Align()
	for ; w.count > 0; w.count -= 8 {
		w.data = append(w.data, byte(w.bits))
		w.bits >>= 8
	}
	return w.data
}
