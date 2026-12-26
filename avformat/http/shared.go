// HTTP protocol for ffmpeg client
// Copyright (c) 2000, 2001 Fabrice Bellard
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

// Ported to Go from libavformat/http.c in FFmpeg 9.1.

package http

import (
	"net/http/cookiejar"
	"slices"

	"github.com/avsuite-go/ffmpeg/avformat"
)

// Shared has the cookies and the connections that several files have in common. Put it in the field Shared of
// [avformat.Access]. A file that is complete then leaves its connection to the next file.
type Shared struct {
	jar  *cookiejar.Jar
	seen map[string]bool // The hosts that already have the cookies of the user.
	idle []*exchange
}

// NewShared makes the common data.
//
// Parameters:
//   - first: a file whose cookies the other files need, or nil. It can also be a file of a different protocol.
func NewShared(first avformat.Resource) *Shared {
	s := &Shared{seen: map[string]bool{}}
	if d, ok := first.(*download); ok {
		s.jar = d.jar
		target := avformat.SplitAddress(d.address)
		s.seen[target.Host] = true
	} else {
		s.jar, _ = cookiejar.New(nil) // Without options, there is no error.
	}
	return s
}

// take returns a connection to a server, or nil. The method accepts a nil receiver.
//
// Parameters:
//   - target: the address of the connection.
func (s *Shared) take(target string) *exchange {
	if s == nil {
		return nil
	}
	i := slices.IndexFunc(s.idle, func(x *exchange) bool { return x.target == target })
	if i < 0 {
		return nil
	}
	x := s.idle[i]
	s.idle = slices.Delete(s.idle, i, i+1)
	return x
}

// give keeps a connection for the next file.
//
// Parameters:
//   - x: a complete exchange.
func (s *Shared) give(x *exchange) {
	const most = 4 // The largest number of connections.
	if s.idle = append(s.idle, x); len(s.idle) > most {
		s.idle[0].close()
		s.idle = slices.Delete(s.idle, 0, 1)
	}
}

// Close closes the connections that no file uses.
func (s *Shared) Close() error {
	for _, x := range s.idle {
		x.close()
	}
	s.idle = nil
	return nil
}
