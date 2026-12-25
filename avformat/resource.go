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
	"strings"

	"github.com/ffmpeg-go/ffmpeg/internal/registry"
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

// Read implements [Resource].
func (m memory) Read(p []byte) (int, error) { return m.Reader.Read(p) }

// Seek implements [Resource].
func (m memory) Seek(offset int64, whence int) (int64, error) { return m.Reader.Seek(offset, whence) }

// Seekable implements [Resource].
func (memory) Seekable() bool { return true }

// Size implements [Resource].
func (m memory) Size() int64 { return m.Reader.Size() }

// Protocol opens the addresses that start with its name and a colon.
type Protocol struct {
	Name string

	// Open opens an address. If write is true, it makes a new resource for output.
	Open func(address string, write bool) (Resource, error)
}

var protocols registry.Registry[Protocol]

// RegisterProtocol adds a protocol. Call it only from an init function.
func RegisterProtocol(p *Protocol) { protocols.Add(p.Name, p) }

// Protocols returns the names of all protocols in order.
func Protocols() []string {
	var names []string
	for p := range protocols.All() {
		names = append(names, p.Name)
	}
	return names
}

// OpenResource opens an address. The part before the first colon selects the protocol. An address without a
// known form of protocol name is the path of a file.
//
// Parameters:
//   - address: the address, such as "sound.wav", "file:sound.wav" or "pipe:1".
//   - write: true for output.
func OpenResource(address string, write bool) (Resource, error) {
	name := "file"
	if prefix, _, found := strings.Cut(address, ":"); found && isProtocolName(prefix) {
		name = prefix
	}
	p := protocols.Get(name)
	if p == nil {
		return nil, fmt.Errorf("protocol %q not found", name)
	}
	return p.Open(address, write)
}

// isProtocolName tells if the text before a colon can be the name of a protocol.
//
// Parameters:
//   - s: the text. One letter is a Windows drive, not a protocol.
func isProtocolName(s string) bool {
	if len(s) < 2 {
		return false
	}
	for _, c := range []byte(s) {
		if !('a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || strings.IndexByte("+-.", c) >= 0) {
			return false
		}
	}
	return true
}
