// HTTP requests for other protocols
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
	"io"

	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// Poster sends data with HTTP requests for a different protocol. If it is possible, the requests use the same connection.
type Poster struct {
	session *session
	last    *exchange
}

// NewPoster makes a Poster.
//
// Parameters:
//   - a: the access of the other protocol.
//   - headers: more header lines. Each line ends with CR and LF.
func NewPoster(a *avformat.Access, headers string) *Poster {
	var o options
	o.read(avutil.NewOptions(nil)) // The options of the user are for the other protocol.
	o.headers, o.keepAlive = headers, 1
	s, _ := newSession("", &o, a) // Without cookies, there is no error.
	return &Poster{session: s}
}

// Post sends data.
//
// Parameters:
//   - address: the address.
//   - data: the data.
//
// The result reads the answer. Read all of it before the next request, because a request can only then use the same connection.
func (p *Poster) Post(address string, data []byte) (io.Reader, error) {
	answer, _, err := p.Send("POST", address, data)
	return answer, err
}

// Send sends a request with any method.
//
// Parameters:
//   - method: the method, such as "DELETE".
//   - address: the address.
//   - data: the data, or nil.
//
// The first result reads the answer. Refer to [Poster.Post]. The second result is the address of the resource that the request made, or empty.
func (p *Poster) Send(method, address string, data []byte) (answer io.Reader, created string, err error) {
	if data == nil {
		data = []byte{} // Without data, the session asks for a part of a file.
	}
	s := p.session
	s.address, s.location, s.method, s.postData = address, address, method, data
	x, err := s.do(request{reuse: p.last})
	p.last = x
	if err != nil {
		return nil, "", err
	}
	if created = x.Header.Get("Location"); created != "" {
		created = avformat.ResolveAddress(s.location, created)
	}
	return x.body, created, nil
}

// Close closes the connection.
func (p *Poster) Close() error {
	p.last.close()
	p.last = nil
	return nil
}
