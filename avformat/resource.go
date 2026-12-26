// Unbuffered input and output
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

// Ported to Go from libavformat/avio.c in FFmpeg 9.1.

package avformat

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/avsuite-go/ffmpeg/avutil"
)

// Resource is an open file, pipe or network connection.
type Resource interface {
	io.Reader
	io.Writer
	io.Seeker
	io.Closer

	// Seekable tells if Seek operates.
	Seekable() bool

	// Size returns the number of bytes, or -1 if it is not known.
	Size() int64
}

// PacketResource is a resource that sends its data in packets, such as a UDP socket.
type PacketResource interface {
	Resource

	// MaxPacketSize returns the largest number of bytes that one call to Write can send, or zero if there is no limit.
	MaxPacketSize() int
}

// ShortSeeker is a seekable resource with slow seek operations, such as a file on a web server.
type ShortSeeker interface {
	// ShortSeek returns the number of bytes for which it is faster to read the data than to do a seek operation.
	ShortSeek() int64
}

// TimeSeeker is a stream whose server can do a seek operation to a time.
type TimeSeeker interface {
	// SeekToTime tells the server to continue at a time. The next data starts a new part of the file.
	SeekToTime(time time.Duration) error
}

// TypedResource is a resource whose server gives its content type.
type TypedResource interface {
	// ContentType returns the type without its parameters, such as "audio/mpeg". It is empty if it is not known.
	ContentType() string
}

// LocatedResource is a resource whose server can send the program to a different address.
type LocatedResource interface {
	// Location returns the address of the data. The addresses in a file are relative to it.
	Location() string
}

// TaggedResource is a resource that gives metadata which is not in the data, such as an internet radio station.
type TaggedResource interface {
	// TakeMetadata returns the metadata that is new since the last call.
	TakeMetadata() avutil.Dict
}

// NotSeekable has the methods of [Resource] that a stream of bytes does not support. Embed it in the type of the stream.
type NotSeekable struct{}

// Seek implements [Resource].
func (NotSeekable) Seek(int64, int) (int64, error) { return 0, errors.ErrUnsupported }

// Seekable implements [Resource].
func (NotSeekable) Seekable() bool { return false }

// Size implements [Resource].
func (NotSeekable) Size() int64 { return -1 }

// nowhere is the resource of a format that does not use a file. It has no contents, and it discards the output.
type nowhere struct{}

// Read implements [Resource].
func (nowhere) Read([]byte) (int, error) { return 0, io.EOF }

// Write implements [Resource].
func (nowhere) Write(p []byte) (int, error) { return len(p), nil }

// Seek implements [Resource].
func (nowhere) Seek(int64, int) (int64, error) { return 0, errors.ErrUnsupported }

// Close implements [Resource].
func (nowhere) Close() error { return nil }

// Seekable implements [Resource].
func (nowhere) Seekable() bool { return false }

// Size implements [Resource].
func (nowhere) Size() int64 { return 0 }

// memory is an input that is in memory.
type memory struct {
	*bytes.Reader
	nowhere
}

// NewMemoryResource makes an input for bytes in memory. A demuxer uses it for a file that is in a packet.
//
// Parameters:
//   - data: the bytes.
func NewMemoryResource(data []byte) Resource { return memory{Reader: bytes.NewReader(data)} }

// Read implements [Resource].
func (m memory) Read(p []byte) (int, error) { return m.Reader.Read(p) }

// Seek implements [Resource].
func (m memory) Seek(offset int64, whence int) (int64, error) { return m.Reader.Seek(offset, whence) }

// Seekable implements [Resource].
func (memory) Seekable() bool { return true }

// Size implements [Resource].
func (m memory) Size() int64 { return m.Reader.Size() }

// NumberedAddress returns the address of one file in a sequence of files.
//
// Parameters:
//   - pattern: the address with "%d" or "%0Nd" at the position of the number. Two percent signs are one percent sign.
//   - number: the number of the file.
func NumberedAddress(pattern string, number int64) (string, error) {
	return numberedAddress(pattern, number, false)
}

// RepeatedAddress does the same as [NumberedAddress], but the pattern can contain the number many times.
//
// Parameters: refer to [NumberedAddress].
func RepeatedAddress(pattern string, number int64) (string, error) {
	return numberedAddress(pattern, number, true)
}

// numberedAddress puts a number into a pattern.
//
// Parameters:
//   - pattern, number: refer to [NumberedAddress].
//   - repeat: true if the pattern can contain the number many times.
func numberedAddress(pattern string, number int64, repeat bool) (string, error) {
	var address strings.Builder
	found, incorrect := false, fmt.Errorf("%q is not a pattern with one number, such as name%%03d", pattern)
	for rest := pattern; rest != ""; {
		text, after, hasNumber := strings.Cut(rest, "%")
		address.WriteString(text)
		if !hasNumber {
			break
		}
		if rest = strings.TrimLeft(after, "0123456789"); rest == "" {
			return "", incorrect
		}
		kind, digits := rest[0], after[:len(after)-len(rest)]
		rest = rest[1:]
		switch {
		case kind == '%':
			address.WriteByte('%')
		case kind == 'd' && (repeat || !found):
			found = true
			width, err := strconv.ParseInt("0"+digits, 10, 32)
			if err != nil {
				return "", incorrect
			}
			if number < 0 {
				width++
			}
			fmt.Fprintf(&address, "%0*d", int(width), number)
		default:
			return "", incorrect
		}
	}
	if !found {
		return "", incorrect
	}
	return address.String(), nil
}
