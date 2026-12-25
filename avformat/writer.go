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
	return &Writer{resource: resource, buffer: make([]byte, 0, size)}
}

// Seekable tells if the writer can go to each position in the output.
func (w *Writer) Seekable() bool { return w.resource.Seekable() }

// Tell returns the position of the next byte.
func (w *Writer) Tell() int64 { return w.start + int64(w.next) }

// Size returns the size of the output. As in FFmpeg, it does not include the bytes in the buffer if the output is
// seekable and already has some bytes.
func (w *Writer) Size() int64 {
	if w.Seekable() && w.start > 0 {
		return w.start
	}
	return w.Tell()
}

// Err returns the first error.
func (w *Writer) Err() error { return w.err }

// Flush sends all bytes to the resource and returns the first error.
func (w *Writer) Flush() error {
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

// Write writes bytes.
//
// Parameters:
//   - p: the bytes.
func (w *Writer) Write(p []byte) {
	if w.next+len(p) > cap(w.buffer) {
		w.Flush()
		if len(p) >= cap(w.buffer) {
			w.send(p)
			return
		}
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

// Uint16 writes a number as 2 little-endian bytes.
func (w *Writer) Uint16(v uint16) { w.Write(binary.LittleEndian.AppendUint16(nil, v)) }

// Uint32 writes a number as 4 little-endian bytes.
func (w *Writer) Uint32(v uint32) { w.Write(binary.LittleEndian.AppendUint32(nil, v)) }

// Uint64 writes a number as 8 little-endian bytes.
func (w *Writer) Uint64(v uint64) { w.Write(binary.LittleEndian.AppendUint64(nil, v)) }
