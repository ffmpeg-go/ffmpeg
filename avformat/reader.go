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
	"bytes"
	"cmp"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// bufferSize is the size of the buffers for input, and for output that is not a file.
const bufferSize = 32768

// Reader reads a resource through a buffer.
//
// The methods for numbers do not return an error. After the end of the input they return zero, and EOF
// returns true. Thus the code for a header can examine the error one time for several fields.
type Reader struct {
	resource Resource
	buffer   []byte
	next     int   // The position of the next byte in the buffer.
	end      int   // The number of valid bytes in the buffer.
	position int64 // The position in the resource of the byte after the valid bytes.
	size     int64
	kept     int64 // The program can go back to all positions that it read before this one.
	eof      bool
	err      error // The first error that is not the end of the input.
}

// NewReader makes a reader.
//
// Parameters:
//   - resource: the resource, at its start.
func NewReader(resource Resource) *Reader { return NewReaderSize(resource, bufferSize) }

// NewReaderSize makes a reader with a buffer that is not the usual one.
//
// Parameters:
//   - resource: the resource, at its start.
//   - size: the number of bytes in the buffer.
func NewReaderSize(resource Resource, size int) *Reader {
	return &Reader{resource: resource, buffer: make([]byte, size), size: resource.Size()}
}

// NewMemoryReader makes a reader for bytes in memory. Its input is seekable.
//
// Parameters:
//   - data: the bytes. They must not change while the reader uses them.
func NewMemoryReader(data []byte) *Reader {
	return &Reader{
		resource: memory{Reader: bytes.NewReader(data)}, buffer: make([]byte, min(len(data)+1, bufferSize)), size: int64(len(data)),
	}
}

// Resource returns the resource. Do not change its position.
func (r *Reader) Resource() Resource { return r.resource }

// Seekable tells if the reader can go to each position in the input.
func (r *Reader) Seekable() bool { return r.resource.Seekable() }

// Size returns the number of bytes in the input, or -1 if it is not known.
func (r *Reader) Size() int64 { return r.size }

// Tell returns the position of the next byte.
func (r *Reader) Tell() int64 { return r.position - int64(r.end-r.next) }

// Earliest returns the lowest position to which the reader can go if the input is not seekable.
func (r *Reader) Earliest() int64 { return r.position - int64(r.end) }

// EOF tells if a read operation reached the end of the input, or found an error.
func (r *Reader) EOF() bool { return r.eof }

// Err returns the first error from the resource. The end of the input is not an error.
func (r *Reader) Err() error { return r.err }

// receive reads from the resource and records the end of the input.
//
// Parameters:
//   - p: the memory for the bytes. It must not be empty.
//
// The result is the number of bytes. It is zero only at the end or after an error.
func (r *Reader) receive(p []byte) int {
	for {
		n, err := r.resource.Read(p)
		r.position += int64(n)
		if n > 0 {
			r.eof = false // A live stream can continue after its end.
			return n
		}
		if err != nil {
			r.eof = true
			if err != io.EOF && r.err == nil {
				r.err = err
			}
			return 0
		}
	}
}

// Keep makes sure that the program can go back to the present position, also if the input is not seekable. The buffer grows as
// far as necessary.
//
// Parameters:
//   - n: the number of bytes that the program can read before it goes back.
func (r *Reader) Keep(n int64) {
	if !r.Seekable() {
		r.kept = r.Tell() + n
	}
}

// keeps tells if the buffer must keep the bytes that the program used. An input that is not seekable keeps them while the
// buffer is small. Thus the program can read a short file that has its tables at the end.
func (r *Reader) keeps() bool {
	return r.position < r.kept || !r.Seekable() && r.end <= bufferSize
}

// refill reads the next bytes into the buffer after the program used all of it. The result is false at the end of the input.
func (r *Reader) refill() bool {
	if r.next == r.end && !r.keeps() {
		r.next, r.end = 0, 0
	} else if len(r.buffer)-r.end < bufferSize {
		buffer := make([]byte, 2*len(r.buffer)+bufferSize)
		copy(buffer, r.buffer[:r.end])
		r.buffer = buffer
	}
	n := r.receive(r.buffer[r.end:])
	r.end += n
	return n > 0
}

// Peek returns the next bytes and does not go past them. The result is shorter at the end of the input.
//
// Parameters:
//   - n: the number of bytes.
func (r *Reader) Peek(n int) []byte {
	if r.end-r.next < n {
		if r.keeps() {
			for next := r.next; r.end-next < n && r.refill(); {
			}
			r.eof = false
			return r.buffer[r.next:min(r.next+n, r.end)]
		}
		buffer := r.buffer
		if len(buffer) < n {
			buffer = make([]byte, n)
		}
		r.end = copy(buffer, r.buffer[r.next:r.end])
		r.buffer, r.next = buffer, 0
		for r.end < n {
			got := r.receive(r.buffer[r.end:])
			if got == 0 {
				break
			}
			r.end += got
		}
		r.eof = false // The program did not read past the end yet.
	}
	return r.buffer[r.next:min(r.next+n, r.end)]
}

// Available returns the number of bytes that the program can read without the resource. If there are none, the function first
// waits for the next bytes. It is zero only at the end of the input.
func (r *Reader) Available() int {
	if r.next == r.end {
		r.Peek(1)
	}
	return r.end - r.next
}

// Next returns the next bytes and goes past them. The result is shorter at the end of the input. It is valid until the next
// operation of the reader.
//
// Parameters:
//   - n: the number of bytes.
func (r *Reader) Next(n int) []byte {
	b := r.Peek(n)
	r.next += len(b)
	r.eof = r.eof || len(b) < n
	return b
}

// Read fills p as far as possible. The result is less than len(p) only at the end of the input.
//
// Parameters:
//   - p: the memory for the bytes.
func (r *Reader) Read(p []byte) int {
	done := 0
	for done < len(p) {
		if r.next == r.end {
			// Read a large block directly, and a small block through the buffer.
			if left := p[done:]; len(left) >= len(r.buffer) && !r.keeps() {
				n := r.receive(left)
				if n == 0 {
					return done
				}
				done += n
				continue
			}
			if !r.refill() {
				return done
			}
		}
		n := copy(p[done:], r.buffer[r.next:r.end])
		r.next += n
		done += n
	}
	return done
}

// Bytes reads the next bytes into new memory.
//
// Parameters:
//   - size: the number of bytes. It can come from a damaged file.
//
// The error is not nil if the input does not have all bytes.
func (r *Reader) Bytes(size int64) ([]byte, error) {
	if size < 0 || size > 1<<30 {
		return nil, fmt.Errorf("the size %d is not correct: %w", size, avutil.ErrInvalidData)
	}
	// A damaged file can give a large size. Thus do not allocate the memory before the data is there.
	const block = 1 << 20
	data := make([]byte, 0, min(size, block))
	for int64(len(data)) < size {
		part := r.Next(int(min(size-int64(len(data)), block)))
		if len(part) == 0 {
			return nil, io.ErrUnexpectedEOF
		}
		data = append(data, part...)
	}
	return data, nil
}

// SeekTo goes to a position in the input. It can go forward if the input is not seekable, because it can read
// the bytes and discard them.
//
// A position after the end of the file is not an error, but the program cannot read there. As in FFmpeg, it is an error if the
// position is near the data in the buffer, and then the program only goes to the last part of the file.
//
// Parameters:
//   - position: the number of bytes from the start of the input.
func (r *Reader) SeekTo(position int64) error {
	if position < 0 {
		return errors.New("negative position")
	}
	if start := r.position - int64(r.end); position >= start && position <= r.position {
		r.next = int(position - start)
		r.eof = false
		return nil
	}
	if r.Seekable() && !r.isNear(position) {
		if size := r.Size(); size >= 0 && position > size && position >= r.position && position <= r.position+bufferSize {
			for !r.eof && r.position < size {
				r.next = r.end
				r.refill()
			}
			r.eof = true
			return io.EOF
		}
		if _, err := r.resource.Seek(position, io.SeekStart); err != nil {
			return err
		}
		r.next, r.end, r.position, r.eof = 0, 0, position, false
		return nil
	}
	if position < r.position {
		return errors.New("the input is not seekable")
	}
	for position > r.position {
		r.next = r.end
		if !r.refill() {
			return io.EOF
		}
	}
	r.next = r.end - int(r.position-position)
	return nil
}

// SeekToTime tells the server of a stream to continue at a time. It discards the data in the buffer.
//
// Parameters:
//   - to: the time.
func (r *Reader) SeekToTime(to time.Duration) error {
	s, ok := r.resource.(TimeSeeker)
	if !ok {
		return avutil.ErrUnsupported
	}
	if err := s.SeekToTime(to); err != nil {
		return err
	}
	r.next, r.end, r.kept, r.eof = 0, 0, 0, false
	return nil
}

// Restart discards all data and sets the position to zero. Use it after the resource started again with different data.
func (r *Reader) Restart() {
	r.next, r.end, r.position, r.kept, r.eof, r.err = 0, 0, 0, 0, false, nil
}

// isNear tells if it is faster to read the data before a position than to do a seek operation.
//
// Parameters:
//   - position: the position in the resource.
func (r *Reader) isNear(position int64) bool {
	s, ok := r.resource.(ShortSeeker)
	return ok && !r.eof && position > r.position && position-r.position <= s.ShortSeek()
}

// Skip goes forward or backward from the current position.
//
// Parameters:
//   - n: the number of bytes.
func (r *Reader) Skip(n int64) error {
	if n == 0 {
		return nil // Do not change the result of EOF.
	}
	return r.SeekTo(r.Tell() + n)
}

// field reads up to 8 bytes. The bytes after the end of the input are zero.
//
// Parameters:
//   - n: the number of bytes.
func (r *Reader) field(n int) []byte {
	if r.end-r.next >= n {
		r.next += n
		return r.buffer[r.next-n : r.next]
	}
	var b [8]byte
	r.Read(b[:n])
	return b[:n]
}

// Uint16 reads a number of 2 bytes.
func (r *Reader) Uint16(order binary.ByteOrder) uint16 { return order.Uint16(r.field(2)) }

// Uint32 reads a number of 4 bytes.
func (r *Reader) Uint32(order binary.ByteOrder) uint32 { return order.Uint32(r.field(4)) }

// Uint64 reads a number of 8 bytes.
func (r *Reader) Uint64(order binary.ByteOrder) uint64 { return order.Uint64(r.field(8)) }

// Byte reads one byte.
func (r *Reader) Byte() byte { return r.field(1)[0] }

// Big16 reads a big-endian number of 2 bytes.
func (r *Reader) Big16() uint16 { return binary.BigEndian.Uint16(r.field(2)) }

// Big24 reads a big-endian number of 3 bytes.
func (r *Reader) Big24() uint32 {
	b := r.field(3)
	return uint32(b[0])<<16 | uint32(b[1])<<8 | uint32(b[2])
}

// Big32 reads a big-endian number of 4 bytes.
func (r *Reader) Big32() uint32 { return binary.BigEndian.Uint32(r.field(4)) }

// Big64 reads a big-endian number of 8 bytes.
func (r *Reader) Big64() uint64 { return binary.BigEndian.Uint64(r.field(8)) }

// LEB128 reads a number that has 7 bits in each byte. The byte with the low bits is first, and the largest bit of a byte tells
// if more bytes follow. The number has 8 bytes at most, and the function ignores the bits that are not in the result.
func (r *Reader) LEB128() (number uint32) {
	for shift := 0; shift < 56; shift += 7 {
		b := r.Byte()
		number |= uint32(b&0x7F) << shift
		if b&0x80 == 0 {
			break
		}
	}
	return number
}

// Tag reads a chunk identifier of 4 characters.
func (r *Reader) Tag() string { return string(r.field(4)) }

// Line reads a line of text, with the character at its end. A line ends with a line feed, a carriage return, both, or a zero
// byte.
//
// Parameters:
//   - most: the largest number of bytes in the result. The function ignores the rest of the line.
func (r *Reader) Line(most int) string {
	var line []byte
	for {
		b := r.Byte()
		if b != 0 && len(line) < most {
			line = append(line, b)
		}
		switch b {
		case '\r':
			if r.Byte() != '\n' && !r.EOF() {
				r.Skip(-1)
			}
			return string(line)
		case '\n', 0:
			return string(line)
		}
	}
}

// TextLine reads a line of text without the characters at its end. The line can have any length. A line ends with a line feed, a
// carriage return, both, or a zero byte.
//
// Parameters:
//   - escaped: true if a backslash makes the subsequent character a part of the line.
//
// The error is [io.EOF] if there are no more lines.
func (r *Reader) TextLine(escaped bool) (string, error) {
	var line []byte
	for previous := byte(' '); ; {
		b := r.Byte()
		if escaped && previous == '\\' || b != '\r' && b != '\n' && b != 0 {
			line, previous = append(line, b), b
			continue
		}
		if b == '\r' && r.Byte() != '\n' && !r.EOF() {
			r.Skip(-1)
		}
		if b == 0 && r.Err() != nil {
			return "", r.Err()
		}
		if b == 0 && len(line) == 0 && r.EOF() {
			return "", io.EOF
		}
		return string(line), nil
	}
}

// Text reads a field with a text. The text ends at the first zero byte or at the end of the field.
//
// Parameters:
//   - size: the number of bytes in the field. A negative number is the same as zero.
//   - most: the largest number of bytes in the result. The function ignores the rest of the text.
//
// The result used is the number of bytes that the function read. It does not read the bytes after a zero byte.
func (r *Reader) Text(size int64, most int) (text string, used int64) {
	var b []byte
	for used < size {
		used++
		c := r.Byte()
		if c == 0 {
			break
		}
		if len(b) < most {
			b = append(b, c)
		}
	}
	return string(b), used
}

// UTF16 reads a text with 16 bits for each unit. The text ends at a zero, at a unit that is not correct, or after size bytes.
//
// Parameters:
//   - size: the largest number of bytes.
//   - order: the byte order.
//
// The result used is the number of bytes that the function read. It can be less than size.
func (r *Reader) UTF16(size int64, order binary.ByteOrder) (text string, used int64) {
	var b []byte
	// next reads a unit. There are only zeros after the last byte.
	next := func() rune {
		if used += 2; used > size {
			return 0
		}
		return rune(r.Uint16(order))
	}
	for used+1 < size {
		c := next()
		if utf16.IsSurrogate(c) {
			if c = utf16.DecodeRune(c, next()); c == utf8.RuneError {
				break
			}
		}
		if c == 0 {
			break
		}
		b = utf8.AppendRune(b, c)
	}
	return string(b), used
}

// ReadPacket reads the data of a packet. If the input ends early, the packet is short and is marked as
// corrupt.
//
// Parameters:
//   - p: the packet.
//   - size: the number of bytes. It can come from a damaged file, thus a negative number gives an error.
//
// The error is [io.EOF] if there are no more bytes, or if the program read past the end before.
func (r *Reader) ReadPacket(p *avcodec.Packet, size int) error {
	if size < 0 {
		return fmt.Errorf("a packet has %d bytes: %w", size, avutil.ErrInvalidData)
	}
	p.Position = r.Tell()
	usable := size
	if size > largePacket && r.size >= 0 {
		usable = int(max(min(int64(size), r.size-p.Position), 1))
	}
	if usable > largePacket && r.size < 0 {
		data, _ := io.ReadAll(io.LimitReader(packetReader{r}, int64(size)))
		p.Allocate(len(data))
		copy(p.Data, data)
	} else {
		p.Allocate(usable)
		p.Data = p.Data[:r.Read(p.Data)]
	}
	n := len(p.Data)
	if n == 0 && (size > 0 || r.eof) {
		p.Release()
		if r.err != nil {
			return r.err
		}
		return io.EOF
	}
	if n == 0 {
		p.Position = -1 // As in FFmpeg, an empty packet has no position.
	}
	if n < size {
		p.Corrupt, r.eof = true, true
	}
	return nil
}

// largePacket is the size of the packets for which the reader does not trust the size in the file. A damaged file can give a
// size that is much larger than the memory.
const largePacket = 5_000_000

// packetReader is a [Reader] with the usual interface of the standard library.
type packetReader struct{ r *Reader }

// Read implements [io.Reader].
func (p packetReader) Read(b []byte) (int, error) {
	n := p.r.Read(b)
	if n == 0 && len(b) > 0 {
		return 0, io.EOF
	}
	return n, nil
}

// AppendPacket reads more data and adds it to a packet. If the input ends early, the packet is marked as corrupt.
//
// Parameters:
//   - p: the packet.
//   - size: the number of bytes. It can come from a damaged file.
//
// The error is [io.EOF] if there are no more bytes.
func (r *Reader) AppendPacket(p *avcodec.Packet, size int) error {
	data := p.Data
	if p.Buffer() != nil {
		data = data[:len(data):len(data)] // The next append must not write to memory that packets can share.
	}
	const block = 1 << 20
	added := 0
	for added < size {
		part := r.Next(min(size-added, block))
		if len(part) == 0 {
			break
		}
		data = append(data, part...)
		added += len(part)
	}
	if added > 0 {
		p.SetBuffer(nil, data)
	}
	p.Corrupt = p.Corrupt || added < size
	if added == 0 && size > 0 {
		return cmp.Or(r.err, io.EOF)
	}
	return nil
}
