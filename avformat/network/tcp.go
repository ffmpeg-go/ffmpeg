// TCP protocol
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

// Ported to Go from libavformat/tcp.c in FFmpeg 9.1.

package network

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"net"
	"syscall"
	"time"

	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	avformat.RegisterProtocol(&avformat.Protocol{Name: "tcp", Options: TCPOptionNames, Open: openTCP})
}

// tcpOptions has the options of a TCP connection.
type tcpOptions struct {
	listen                  int
	localAddress, localPort string
	timeout                 time.Duration // The limit for one operation. It is negative if the user did not give it.
	acceptTimeout           time.Duration
	sendBuffer, readBuffer  int
	segment                 int // The largest size of a TCP segment, or -1.
	noDelay, keepAlive      bool
}

// read reads the options.
//
// Parameters:
//   - o: the options.
func (t *tcpOptions) read(o *avutil.Options) {
	t.listen = o.Int("listen", 0, 0, 2)
	t.localAddress, t.localPort = o.String("local_addr", ""), o.String("local_port", "")
	t.timeout = microseconds(o, "timeout", "rw_timeout")
	t.acceptTimeout = time.Duration(o.Int("listen_timeout", -1, -1, math.MaxInt32)) * time.Millisecond
	t.sendBuffer = o.Int("send_buffer_size", -1, -1, math.MaxInt32)
	t.readBuffer = o.Int("recv_buffer_size", -1, -1, math.MaxInt32)
	t.segment = o.Int("tcp_mss", -1, -1, math.MaxInt32)
	t.noDelay, t.keepAlive = o.Bool("tcp_nodelay", false), o.Bool("tcp_keepalive", false)
}

// TCPOptionNames lists the options of a TCP connection.
var TCPOptionNames = avformat.OptionNames(new(tcpOptions).read)

// These are the time limits for a new connection.
const (
	connectTimeout = 5 * time.Second
	nextAttempt    = 200 * time.Millisecond // After this time, also try an address of the other IP version.
)

// openTCP opens "tcp://host:port". With the option listen, it waits for a client.
//
// Parameters: refer to [avformat.Protocol].
func openTCP(address string, a *avformat.Access) (avformat.Resource, error) {
	var o tcpOptions
	if err := a.ReadOptions(address, o.read); err != nil {
		return nil, err
	}
	target := avformat.SplitAddress(address)
	if target.Port <= 0 {
		return nil, errors.New("the address has no port")
	}
	var conn net.Conn
	var err error
	switch o.listen {
	case 0:
		conn, err = o.connect(a.Context, target.HostPort())
	case 1:
		conn, err = o.wait(a.Context, target.HostPort())
	default:
		err = errors.New("a server for several clients is not possible here; use listen=1")
	}
	if err != nil {
		return nil, err
	}
	if tcp, ok := conn.(*net.TCPConn); ok {
		o.apply(tcp)
	}
	return NewStream(a.Context, conn, o.timeout), nil
}

// connect connects to a server.
//
// Parameters:
//   - ctx: the context that stops the attempt.
//   - address: the host and the port.
func (t *tcpOptions) connect(ctx context.Context, address string) (net.Conn, error) {
	d := net.Dialer{Timeout: connectTimeout, FallbackDelay: nextAttempt, KeepAlive: -1, Control: t.control}
	if t.timeout > 0 {
		d.Timeout = t.timeout
	}
	if t.localAddress != "" || t.localPort != "" {
		local, err := net.ResolveTCPAddr("tcp", net.JoinHostPort(t.localAddress, cmp.Or(t.localPort, "0")))
		if err != nil {
			return nil, fmt.Errorf("local address: %w", err)
		}
		d.LocalAddr = local
	}
	return d.DialContext(ctx, "tcp", address)
}

// wait waits for a client.
//
// Parameters:
//   - ctx: the context that stops the wait.
//   - address: the host and the port of this program.
func (t *tcpOptions) wait(ctx context.Context, address string) (net.Conn, error) {
	config := net.ListenConfig{Control: t.control, KeepAlive: -1}
	listener, err := config.Listen(ctx, "tcp", address)
	if err != nil {
		return nil, err
	}
	return accept(ctx, listener, t.acceptTimeout)
}

// control changes a socket before its connection.
//
// Parameters: refer to [net.Dialer].
func (t *tcpOptions) control(_, _ string, c syscall.RawConn) error {
	if t.segment <= 0 {
		return nil
	}
	return setSegmentSize(c, t.segment)
}

// apply changes the properties of a connection. As in FFmpeg, a failure has no effect on the connection.
//
// Parameters:
//   - conn: the connection.
func (t *tcpOptions) apply(conn *net.TCPConn) {
	conn.SetNoDelay(t.noDelay)
	conn.SetKeepAlive(t.keepAlive)
	if t.sendBuffer > 0 {
		conn.SetWriteBuffer(t.sendBuffer)
	}
	if t.readBuffer > 0 {
		conn.SetReadBuffer(t.readBuffer)
	}
}
