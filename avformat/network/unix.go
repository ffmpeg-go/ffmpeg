// Unix socket protocol
// Copyright (c) 2013 Luca Barbato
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

// Ported to Go from libavformat/unix.c in FFmpeg 9.1.

package network

import (
	"context"
	"errors"
	"math"
	"net"
	"os"
	"strings"
	"time"

	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	avformat.RegisterProtocol(&avformat.Protocol{
		Name: "unix", Options: avformat.OptionNames(new(unixOptions).read), Open: openUnix,
	})
}

// socketType is the type of a Unix socket.
type socketType int

// These are the values of [socketType].
const (
	streamSocket socketType = iota
	datagramSocket
	packetSocket
)

// networkNames has the names of the types in the package net.
var networkNames = [...]string{streamSocket: "unix", datagramSocket: "unixgram", packetSocket: "unixpacket"}

// unixOptions has the options of a Unix socket.
type unixOptions struct {
	listen     bool
	kind       socketType
	open       time.Duration // The limit for a new connection.
	timeout    time.Duration // The limit for one operation.
	packetSize int
}

// read reads the options.
//
// Parameters:
//   - o: the options.
func (u *unixOptions) read(o *avutil.Options) {
	u.listen = o.Bool("listen", false)
	u.kind = avutil.Choice(o, "type", streamSocket, map[string]socketType{
		"stream": streamSocket, "datagram": datagramSocket, "seqpacket": packetSocket,
	})
	u.timeout = microseconds(o, "rw_timeout")
	if u.open = time.Duration(o.Int("timeout", -1, -1, math.MaxInt32)) * time.Millisecond; u.open < 0 {
		u.open = u.timeout
	}
	u.packetSize = o.Int("pkt_size", 0, 0, math.MaxInt32)
}

// openUnix opens "unix:path". With the option listen, it makes the socket.
//
// Parameters: refer to [avformat.Protocol].
func openUnix(address string, a *avformat.Access) (avformat.Resource, error) {
	var u unixOptions
	if err := a.ReadOptions("", u.read); err != nil {
		return nil, err
	}
	conn, err := u.connect(a.Context, strings.TrimPrefix(address, "unix:"))
	if err != nil {
		return nil, err
	}
	s := NewStream(a.Context, conn, u.timeout)
	if u.kind != streamSocket {
		s.packetSize = u.packetSize
	}
	return s, nil
}

// connect opens or makes the socket.
//
// Parameters:
//   - ctx: the context that stops the attempt.
//   - path: the path of the socket.
func (u *unixOptions) connect(ctx context.Context, path string) (net.Conn, error) {
	network := networkNames[u.kind]
	if !u.listen {
		d := net.Dialer{Timeout: max(u.open, 0)}
		return d.DialContext(ctx, network, path)
	}
	if u.kind == datagramSocket {
		conn, err := net.ListenUnixgram(network, &net.UnixAddr{Name: path, Net: network})
		if err != nil {
			return nil, err
		}
		return &ownSocket{conn, path}, nil
	}
	var config net.ListenConfig
	listener, err := config.Listen(ctx, network, path)
	if err != nil {
		return nil, err
	}
	return accept(ctx, listener, u.open)
}

// ownSocket is a socket for datagrams that this program made.
type ownSocket struct {
	*net.UnixConn
	path string
}

// Close closes the socket and removes its file.
func (s *ownSocket) Close() error { return errors.Join(s.UnixConn.Close(), os.Remove(s.path)) }
