// Buffered input and output
// Copyright (c) 2000, 2001, 2002 Fabrice Bellard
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

// Ported to Go from libavformat/aviobuf.c in FFmpeg 9.1.

package avformat

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"slices"
	"unicode/utf16"
	"unicode/utf8"
)

// fileBufferSize is the size of the buffer for output to a file. Large blocks are faster on network drives.
const fileBufferSize = 262144

// Writer writes to a resource through a buffer.
//
// The methods do not return an error. The writer keeps the first error, and Err and Flush return it.
type Writer struct {
	resource Resource
	buffer   []byte // The bytes that are not in the resource yet.
	next     int    // The position of the next byte in the buffer.
	start    int64  // The position in the resource of the first byte in the buffer.
	size     int64  // The largest position that the writer wrote in the resource.
	packets  bool   // The resource sends one packet for each write operation. The buffer has the size of a packet.
	err      error
}

// NewWriter makes a writer.
//
// Parameters:
//   - resource: the resource, at its start.
func NewWriter(resource Resource) *Writer {
	size := bufferSize
	if resource.Seekable() {
		size = fileBufferSize
	}
	w := &Writer{resource: resource}
	if packet := w.PacketSize(); packet > 0 {
		size, w.packets = packet, true
	}
	w.buffer = make([]byte, 0, size)
	return w
}

// Restart continues with a different resource. The writer forgets all data before that. A muxer that divides its output into files
// uses it, because the muxer in it can keep the writer.
//
// Parameters:
//   - resource: the resource, at its start. It is nil if the writer must discard the data.
func (w *Writer) Restart(resource Resource) {
	if resource == nil {
		resource = nowhere{}
	}
	*w = *NewWriter(resource)
}

// Resource returns the resource that gets the data. It is nil for a writer from [NewMemoryWriter].
func (w *Writer) Resource() Resource { return w.resource }

// PacketSize returns the largest packet if the resource sends one packet for each write operation. If not, it returns zero.
func (w *Writer) PacketSize() int {
	if p, ok := w.resource.(PacketResource); ok {
		return max(p.MaxPacketSize(), 0)
	}
	return 0
}

// NewMemoryWriter makes a writer that keeps all bytes in memory. Contents returns them.
func NewMemoryWriter() *Writer { return &Writer{} }

// Contents returns the bytes of a writer from [NewMemoryWriter]. They are valid until the next operation of the writer.
func (w *Writer) Contents() []byte { return w.buffer }

// Reset removes all bytes from a writer of [NewMemoryWriter].
func (w *Writer) Reset() { w.buffer, w.next = w.buffer[:0], 0 }

// Seekable tells if the writer can go to each position in the output.
func (w *Writer) Seekable() bool { return w.resource != nil && w.resource.Seekable() }

// Tell returns the position of the next byte.
func (w *Writer) Tell() int64 { return w.start + int64(w.next) }

// Size returns the largest position that the writer wrote in the resource. As in FFmpeg, it does not include the bytes in the buffer.
func (w *Writer) Size() int64 { return w.size }

// Err returns the first error.
func (w *Writer) Err() error { return w.err }

// Close writes the remaining data and closes the resource.
func (w *Writer) Close() error {
	if w.resource == nil {
		return w.err
	}
	return errors.Join(w.Flush(), w.resource.Close())
}

// Flush sends all bytes to the resource and returns the first error.
func (w *Writer) Flush() error {
	if w.resource == nil {
		return w.err
	}
	position := w.Tell()
	w.send(w.buffer)
	w.buffer, w.next = w.buffer[:0], 0
	// After a seek operation in the buffer, the position is not at the end of the buffer.
	if w.start != position {
		w.seekResource(position)
	}
	return w.err
}

// send writes bytes to the resource. It does nothing after an error.
//
// Parameters:
//   - p: the bytes.
func (w *Writer) send(p []byte) {
	if w.err == nil && len(p) > 0 {
		_, w.err = w.resource.Write(p)
	}
	w.start += int64(len(p))
	w.size = max(w.size, w.start)
}

// seekResource goes to a position in the resource. The buffer must be empty.
//
// Parameters:
//   - position: the number of bytes from the start of the output.
func (w *Writer) seekResource(position int64) {
	if w.err == nil {
		_, w.err = w.resource.Seek(position, io.SeekStart)
	}
	w.start = position
}

// reserve makes space in the buffer.
//
// Parameters:
//   - n: the number of bytes. If the buffer of a resource is smaller, the function only makes the buffer empty.
func (w *Writer) reserve(n int) {
	if w.next+n <= cap(w.buffer) {
		return
	}
	if w.resource == nil {
		w.buffer = slices.Grow(w.buffer, w.next+n-len(w.buffer))
		return
	}
	w.Flush()
}

// Write writes bytes.
//
// Parameters:
//   - p: the bytes.
func (w *Writer) Write(p []byte) {
	for w.packets && w.next+len(p) > cap(w.buffer) {
		n := copy(w.buffer[w.next:cap(w.buffer)], p)
		w.buffer, w.next, p = w.buffer[:cap(w.buffer)], cap(w.buffer), p[n:]
		w.Flush()
	}
	if w.reserve(len(p)); w.next+len(p) > cap(w.buffer) {
		w.send(p) // The buffer is empty.
		return
	}
	end := w.next + len(p)
	if end > len(w.buffer) {
		w.buffer = w.buffer[:end]
	}
	copy(w.buffer[w.next:], p)
	w.next = end
}

// Printf writes formatted text.
//
// Parameters:
//   - format: the format, as in [fmt.Printf].
//   - values: the values.
func (w *Writer) Printf(format string, values ...any) {
	w.Write(fmt.Appendf(nil, format, values...))
}

// CanSeekTo tells if [Writer.SeekTo] can go to a position.
//
// Parameters:
//   - position: the number of bytes from the start of the output.
func (w *Writer) CanSeekTo(position int64) bool {
	return w.Seekable() || position >= w.start && position <= w.start+int64(len(w.buffer))
}

// MakeSpace moves the end of the output to a later position. The writer must be at the end, and it stays there. The bytes
// in the space are not important.
//
// Parameters:
//   - start: the position of the first byte to move.
//   - size: the number of bytes to add before this byte.
func (w *Writer) MakeSpace(start, size int64) error {
	end := w.Tell()
	if err := w.Flush(); err != nil {
		return err
	}
	// The last part moves first, because the new position of a part is the old position of a later part.
	part := make([]byte, 1<<20)
	for left := end - start; left > 0; {
		n := min(left, int64(len(part)))
		left -= n
		if w.seekResource(start + left); w.err == nil {
			_, w.err = io.ReadFull(w.resource, part[:n])
		}
		w.seekResource(start + left + size)
		w.send(part[:n])
	}
	w.seekResource(end + size)
	return w.err
}

// SeekTo goes to a position in the output. If the output is not seekable, only the positions in the buffer are
// possible.
//
// Parameters:
//   - position: the number of bytes from the start of the output.
func (w *Writer) SeekTo(position int64) {
	if offset := position - w.start; offset >= 0 && offset <= int64(len(w.buffer)) {
		w.next = int(offset)
		return
	}
	if !w.Seekable() {
		if w.err == nil {
			w.err = errors.New("the output is not seekable")
		}
		return
	}
	w.Flush()
	w.seekResource(position)
}

// WriteString writes the bytes of a text.
//
// Parameters:
//   - s: the text.
func (w *Writer) WriteString(s string) { w.Write([]byte(s)) }

// Zeros writes bytes with the value zero.
//
// Parameters:
//   - n: the number of bytes.
func (w *Writer) Zeros(n int) { w.Write(make([]byte, max(n, 0))) }

// field reserves the memory for a number.
//
// Parameters:
//   - n: the number of bytes, which is a maximum of 8.
func (w *Writer) field(n int) []byte {
	w.reserve(n)
	start := w.next
	w.next += n
	w.buffer = w.buffer[:max(len(w.buffer), w.next)]
	return w.buffer[start:w.next]
}

// Byte writes one byte.
func (w *Writer) Byte(v byte) { w.field(1)[0] = v }

// Uint16 writes a number as 2 little-endian bytes.
func (w *Writer) Uint16(v uint16) { binary.LittleEndian.PutUint16(w.field(2), v) }

// Uint32 writes a number as 4 little-endian bytes.
func (w *Writer) Uint32(v uint32) { binary.LittleEndian.PutUint32(w.field(4), v) }

// Uint64 writes a number as 8 little-endian bytes.
func (w *Writer) Uint64(v uint64) { binary.LittleEndian.PutUint64(w.field(8), v) }

// Big16 writes a number as 2 big-endian bytes.
func (w *Writer) Big16(v uint16) { binary.BigEndian.PutUint16(w.field(2), v) }

// Big24 writes the last 24 bits of a number as 3 big-endian bytes.
func (w *Writer) Big24(v uint32) {
	b := w.field(3)
	b[0], b[1], b[2] = byte(v>>16), byte(v>>8), byte(v)
}

// Big32 writes a number as 4 big-endian bytes.
func (w *Writer) Big32(v uint32) { binary.BigEndian.PutUint32(w.field(4), v) }

// Big64 writes a number as 8 big-endian bytes.
func (w *Writer) Big64(v uint64) { binary.BigEndian.PutUint64(w.field(8), v) }

// UTF16 writes a text with 16 bits for each unit in the little-endian order, and a zero after it. The function ignores bytes
// that are not correct UTF-8. The result is the number of bytes.
//
// Parameters:
//   - text: the text.
func (w *Writer) UTF16(text string) int {
	start := w.Tell()
	for len(text) > 0 {
		c, size := utf8.DecodeRuneInString(text)
		text = text[size:]
		if c == utf8.RuneError && size == 1 {
			continue
		}
		for _, unit := range utf16.AppendRune(nil, c) {
			w.Uint16(unit)
		}
	}
	w.Uint16(0)
	return int(w.Tell() - start)
}

// LEB128 writes a number with 7 bits in each byte. Refer to [Reader.LEB128].
func (w *Writer) LEB128(v uint32) {
	for ; v >= 0x80; v >>= 7 {
		w.Byte(byte(v) | 0x80)
	}
	w.Byte(byte(v))
}
