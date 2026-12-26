// Access to the files that a playlist contains
// Copyright (c) 2010 Martin Storsjo
// Copyright (c) 2013 Anssi Hannula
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

// Ported to Go from libavformat/hls.c in FFmpeg 9.1.

// Package fetch opens the files that a playlist contains, such as the segments of a stream. The demuxers for HLS and MPEG-DASH use it.
package fetch

import (
	"context"
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/ffmpeg-go/ffmpeg/avformat"
	"github.com/ffmpeg-go/ffmpeg/avformat/http"
	"github.com/ffmpeg-go/ffmpeg/avutil"
)

// All is the value of the options for extensions that permits all files.
const All = "ALL"

// Loader opens files. The files on web servers use the same connections.
type Loader struct {
	Access     avformat.Access
	Extensions string   // The extensions that a file of the computer can have, with commas between them, or [All].
	Protocols  []string // The protocols that the playlist can use.

	shared *http.Shared
}

// New makes a loader.
//
// Parameters:
//   - in: the input with the playlist.
//   - extensions: refer to [Loader].
//   - options: more options for the protocols.
//   - protocols: refer to [Loader].
func New(in *avformat.Input, extensions string, options map[string]string, protocols ...string) *Loader {
	l := &Loader{Access: in.Access, Extensions: extensions, Protocols: protocols, shared: http.NewShared(in.Reader.Resource())}
	l.Access.Shared = l.shared
	if l.Access.Warn = in.Warn; l.Access.Context == nil {
		l.Access.Context = context.Background()
	}
	l.Access = *l.Access.With(avformat.ForReading, options)
	if l.Access.Allowed == "" && l.Access.Options["protocol_whitelist"] == "" {
		// The playlist has the same limits as an address that the first file contains.
		if p, err := avformat.ProtocolOf(in.Address); err == nil {
			l.Access.Allowed = p.Allowed
		}
	}
	return l
}

// Open opens a file.
//
// Parameters:
//   - address: the address.
//   - options: more options for the protocol, or nil.
func (l *Loader) Open(address string, options map[string]string) (avformat.Resource, error) {
	protocol, err := avformat.ProtocolOf(address)
	if err != nil {
		return nil, err
	}
	if !slices.Contains(l.Protocols, protocol.Name) {
		return nil, fmt.Errorf("a playlist cannot use the protocol of %q", address)
	}
	if protocol.Name == "file" && l.Extensions != All && !HasExtension(address, l.Extensions) {
		return nil, fmt.Errorf("the extension of %q is not a common multimedia extension, blocked for security reasons; "+
			"to permit it, change the option allowed_extensions, or set it to ALL", address)
	}
	access := l.Access
	if options != nil {
		access.Options = maps.Clone(access.Options)
		maps.Copy(access.Options, options)
	}
	return access.Open(address)
}

// Close closes the connections that no file uses.
func (l *Loader) Close() error { return l.shared.Close() }

// Span is a file, or a part of a file.
type Span struct {
	Address string
	Offset  int64
	Size    int64 // It is -1 for a full file.
}

// End returns the position after the part.
func (s *Span) End() int64 { return s.Offset + s.Size }

// Part reads a part of a file.
type Part struct {
	avformat.NotSeekable
	file avformat.Resource
	left int64 // The number of bytes that the program can still read, or -1 to read all.
	end  int64 // The end of the data that the program asked the server for, or -1.
}

// NewPart makes a part that has all data of a file.
//
// Parameters:
//   - file: the file. The part closes it.
func NewPart(file avformat.Resource) *Part { return &Part{file: file, left: -1, end: -1} }

// OpenPart opens a part of a file.
//
// Parameters:
//   - s: the part.
//   - end: the end of the data that the program will need from the same file. It has no effect for a full file.
func (l *Loader) OpenPart(s Span, end int64) (*Part, error) {
	var options map[string]string
	if s.Size >= 0 {
		options = map[string]string{"offset": strconv.FormatInt(s.Offset, 10), "end_offset": strconv.FormatInt(end, 10)}
	} else {
		end = -1
	}
	file, err := l.Open(s.Address, options)
	if err != nil {
		return nil, err
	}
	if s.Offset > 0 && !IsWeb(s.Address) {
		if _, err := file.Seek(s.Offset, io.SeekStart); err != nil {
			file.Close()
			return nil, err
		}
	}
	return &Part{file: file, left: s.Size, end: end}, nil
}

// maxHeader is the largest size of the header for the segments.
const maxHeader = 1 << 20

// ReadHeader reads the part of a file that contains the header for some segments.
//
// Parameters:
//   - file: the part. The function closes it.
func ReadHeader(file *Part) ([]byte, error) {
	defer file.Close()
	return io.ReadAll(io.LimitReader(file, maxHeader))
}

// Read implements [avformat.Resource].
func (p *Part) Read(b []byte) (int, error) {
	if p.left == 0 {
		return 0, io.EOF
	}
	if p.left > 0 {
		b = b[:min(int64(len(b)), p.left)]
	}
	n, err := p.file.Read(b)
	if p.left > 0 {
		p.left -= int64(n)
	}
	return n, err
}

// Continue lets the part also read the data after it. The result is false if the program did not ask the server for this data.
//
// Parameters:
//   - next: the part of the same file that directly follows.
func (p *Part) Continue(next Span) bool {
	if next.End() > p.end {
		return false
	}
	p.left = next.Size
	return true
}

// Write implements [avformat.Resource].
func (p *Part) Write([]byte) (int, error) { return 0, avutil.ErrUnsupported }

// Close implements [avformat.Resource].
func (p *Part) Close() error { return p.file.Close() }

// IsWeb tells if a file is on a web server.
//
// Parameters:
//   - address: the address.
func IsWeb(address string) bool { return strings.HasPrefix(address, "http") }

// HasExtension tells if the name of a file has one of some extensions.
//
// Parameters:
//   - address: the address. The program does not remove the query of the address.
//   - list: the extensions, with commas between them.
func HasExtension(address, list string) bool {
	i := strings.LastIndexByte(address, '.')
	return i >= 0 && slices.ContainsFunc(strings.Split(list, ","), func(e string) bool { return e == All || strings.EqualFold(e, address[i+1:]) })
}

// maxPlaylist is the largest size of a playlist.
const maxPlaylist = 64 << 20

// ReadText reads the text of a playlist.
//
// Parameters:
//   - r: reads the data.
//   - file: the file.
//   - address: the address that the program opened.
//
// The second result is the address of the data. The server can have a different address than the one that the program opened.
func ReadText(r io.Reader, file avformat.Resource, address string) ([]byte, string, error) {
	text, err := io.ReadAll(io.LimitReader(r, maxPlaylist))
	return text, Location(file, address), err
}

// Location returns the address of the data in a file.
//
// Parameters:
//   - file: the file.
//   - address: the address that the program opened.
func Location(file avformat.Resource, address string) string {
	if located, ok := file.(avformat.LocatedResource); ok {
		return located.Location()
	}
	return address
}

// Rest reads the rest of the data of a [avformat.Reader].
type Rest struct{ *avformat.Reader }

// Read implements [io.Reader].
func (r Rest) Read(p []byte) (int, error) {
	n := r.Reader.Read(p)
	if n > 0 || len(p) == 0 {
		return n, nil
	}
	if err := r.Err(); err != nil {
		return 0, err
	}
	return 0, io.EOF
}

// Peek returns the next bytes of a file. The caller must keep them for the next read operation. The result is shorter if there is no
// more data.
//
// Parameters:
//   - r: the file.
//   - size: the number of bytes.
func Peek(r io.Reader, size int) []byte {
	data := make([]byte, size)
	n, _ := io.ReadFull(r, data)
	return data[:n]
}
