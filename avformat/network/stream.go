// Connections
// Copyright (c) 2007 The FFmpeg Project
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

// Ported to Go from libavformat/network.c in FFmpeg 9.1.

// Package network contains the protocols that connect computers: TCP, UDP, TLS, Unix sockets and HTTP tunnels.
package network

import (
	"context"
	"net"
	"time"

	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// Stream is a connection that a context can interrupt, and that has a time limit for each operation. It is a
// [avformat.Resource] and a [net.Conn], thus a different protocol can use it as its transport.
type Stream struct {
	net.Conn
	avformat.NotSeekable
	guard
	packetSize int // The largest number of bytes in a write operation, or zero.
}

// past is a time limit that stops an operation immediately.
var past = time.Unix(1, 0)

// guard stops the operations of a connection.
type guard struct {
	context context.Context
	timeout time.Duration // The limit for one operation, or zero.
	release func() bool   // It stops the wait for the end of the context.
}

// deadliner is a connection that supports time limits.
type deadliner interface{ SetDeadline(time.Time) error }

// newGuard starts to wait for the end of the context.
//
// Parameters:
//   - ctx: the context.
//   - conn: the connection.
//   - timeout: the limit for one operation, or zero.
func newGuard(ctx context.Context, conn deadliner, timeout time.Duration) guard {
	return guard{ctx, max(timeout, 0), context.AfterFunc(ctx, func() { conn.SetDeadline(past) })}
}

// start prepares an operation.
//
// Parameters:
//   - set: the function that sets the time limit for this type of operation.
func (g *guard) start(set func(time.Time) error) error {
	if g.timeout > 0 {
		set(time.Now().Add(g.timeout))
	}
	// Examine the context after the new time limit, because the end of the context also changes the limit.
	return g.context.Err()
}

// result returns the error of an operation. If the context stopped the operation, it is the error of the context.
//
// Parameters:
//   - err: the error of the connection.
func (g *guard) result(err error) error {
	if err != nil && g.context.Err() != nil {
		return g.context.Err()
	}
	return err
}

// NewStream adds the interrupt and the time limit to a connection.
//
// Parameters:
//   - ctx: the context that stops the operations.
//   - conn: the connection.
//   - timeout: the limit for one operation, or zero.
func NewStream(ctx context.Context, conn net.Conn, timeout time.Duration) *Stream {
	return &Stream{Conn: conn, guard: newGuard(ctx, conn, timeout)}
}

// Read implements [avformat.Resource].
func (s *Stream) Read(p []byte) (int, error) {
	if err := s.start(s.SetReadDeadline); err != nil {
		return 0, err
	}
	n, err := s.Conn.Read(p)
	return n, s.result(err)
}

// Write implements [avformat.Resource].
func (s *Stream) Write(p []byte) (int, error) {
	if err := s.start(s.SetWriteDeadline); err != nil {
		return 0, err
	}
	n, err := s.Conn.Write(p)
	return n, s.result(err)
}

// MaxPacketSize implements [avformat.PacketResource].
func (s *Stream) MaxPacketSize() int { return s.packetSize }

// Close implements [avformat.Resource].
func (s *Stream) Close() error {
	s.release()
	return s.Conn.Close()
}

// Dial opens a connection for a protocol that uses it as its transport.
//
// Parameters:
//   - address: the address. Its protocol must be a type of connection, such as "tcp" or "tls".
//   - a: the access of the protocol that needs the connection.
//   - options: the options that replace or complete the options of the user.
func Dial(address string, a *avformat.Access, options map[string]string) (*Stream, error) {
	resource, err := a.With(avformat.ForReading|avformat.ForWriting, options).Open(address)
	if err != nil {
		return nil, err
	}
	s, ok := resource.(*Stream)
	if !ok {
		resource.Close()
		return nil, &net.AddrError{Err: "not a type of connection", Addr: address}
	}
	return s, nil
}

// accept waits for one client, and then closes the listener.
//
// Parameters:
//   - ctx: the context that stops the wait.
//   - listener: the listener.
//   - timeout: the longest wait, or a value that is not positive.
func accept(ctx context.Context, listener net.Listener, timeout time.Duration) (net.Conn, error) {
	defer listener.Close()
	defer context.AfterFunc(ctx, func() { listener.Close() })()
	if l, ok := listener.(deadliner); ok && timeout > 0 {
		l.SetDeadline(time.Now().Add(timeout))
	}
	conn, err := listener.Accept()
	if err != nil && ctx.Err() != nil {
		err = ctx.Err()
	}
	return conn, err
}

// microseconds reads an option with a number of microseconds. The result is negative if there is no such option.
//
// Parameters:
//   - o: the options.
//   - names: the names of the option. The first name that the user gave has priority.
func microseconds(o *avutil.Options, names ...string) time.Duration {
	result := -1
	for _, name := range names {
		if value := o.Int(name, -1, -1, 1<<53); result < 0 {
			result = value
		}
	}
	if result < 0 {
		return -1
	}
	return time.Duration(result) * time.Microsecond
}
