// RTSP over HTTP
// Copyright (c) 2002 Fabrice Bellard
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

// Ported to Go from libavformat/rtsp.c in FFmpeg 9.1.

package rtsp

import (
	"bufio"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"strings"

	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/network"
	"github.com/avsuite-go/ffmpeg/internal/httpauth"
)

// tunnel is a control connection through a web server or a firewall that only accepts HTTP. The data from the server is the endless reply to
// the command GET. The data to the server is the body of the command POST on a second connection, in base64.
type tunnel struct {
	down   *network.Stream
	reader *bufio.Reader // It reads from the first connection.
	up     *network.Stream
}

// openTunnel opens the two connections.
//
// Parameters:
//   - access: the access to the network.
//   - owner: the address of the server, with the name and the password of the user.
//   - uri: the address of the session.
//   - encrypted: true for HTTPS.
//   - state: the information from the server about the password.
func openTunnel(access *avformat.Access, owner avformat.Address, uri string, encrypted bool, state *httpauth.State) (*tunnel, error) {
	target := avformat.Address{Scheme: "tcp", Host: owner.Host, Port: owner.Port}
	protocol := "http"
	if encrypted {
		protocol, target.Scheme = "https", "tls"
	}
	if err := access.Permits(protocol); err != nil {
		return nil, err
	}
	path := avformat.SplitAddress(uri).Path
	if path == "" {
		path = "/"
	}
	user, password, _ := owner.Credentials()
	cookie := fmt.Sprintf("%016x", rand.Uint64())

	// request sends the headers of a command on a new connection.
	request := func(method string, headers ...string) (*network.Stream, error) {
		conn, err := network.Dial(target.String(), access, nil)
		if err != nil {
			return nil, err
		}
		lines := append([]string{
			method + " " + path + " HTTP/1.0", "User-Agent: " + userAgent, "Host: " + target.HostPort(),
			"x-sessioncookie: " + cookie, "Pragma: no-cache", "Cache-Control: no-cache",
		}, headers...)
		if user != "" {
			if value := state.Header(user, password, path, method); value != "" {
				lines = append(lines, "Authorization: "+value)
			}
		}
		if _, err := io.WriteString(conn, strings.Join(append(lines, "", ""), "\r\n")); err != nil {
			conn.Close()
			return nil, err
		}
		return conn, nil
	}

	for attempt := 0; ; attempt++ {
		down, err := request("GET", "Accept: application/x-rtsp-tunnelled")
		if err != nil {
			return nil, err
		}
		t := &tunnel{down: down, reader: bufio.NewReader(down)}
		reply, err := readMessage(t.reader)
		if err == nil && reply.status == statusUnauthorized && attempt == 0 && user != "" {
			for _, value := range reply.header["www-authenticate"] {
				state.Challenge(value)
			}
			down.Close()
			continue
		}
		if err == nil && reply.status != statusOK {
			err = &statusError{"GET", reply.reason, reply.status, ""}
		}
		if err == nil {
			// The server does not reply to this command. The length has no meaning, but some firewalls need it.
			t.up, err = request("POST", "Content-Type: application/x-rtsp-tunnelled", "Content-Length: 32767",
				"Expires: Sun, 9 Jan 1972 00:00:00 GMT")
		}
		if err != nil {
			down.Close()
			return nil, err
		}
		return t, nil
	}
}

// Read implements [connection].
func (t *tunnel) Read(b []byte) (int, error) { return t.reader.Read(b) }

// Write implements [connection]. Each call must have a complete message, because the text in base64 can end with padding.
func (t *tunnel) Write(b []byte) (int, error) {
	if _, err := io.WriteString(t.up, base64.StdEncoding.EncodeToString(b)); err != nil {
		return 0, err
	}
	return len(b), nil
}

// Close implements [connection].
func (t *tunnel) Close() error { return errors.Join(t.down.Close(), t.up.Close()) }

// RemoteAddr implements [connection].
func (t *tunnel) RemoteAddr() net.Addr { return t.down.RemoteAddr() }

// LocalAddr implements [connection].
func (t *tunnel) LocalAddr() net.Addr { return t.down.LocalAddr() }
