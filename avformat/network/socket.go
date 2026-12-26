// UDP sockets for other protocols
// Copyright (c) 2026 The ffmpeg-go authors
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

package network

import (
	"context"
	"net"
	"net/netip"

	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// OpenSocket opens a UDP socket for a protocol that controls the packets itself. The result also has the address of the target. It is
// not valid if the address of the user has no host.
//
// Parameters:
//   - ctx: the context that stops the attempt.
//   - address: the address of the user.
//   - listens: true to use the port of the address for the socket. If the host is a multicast group, the socket joins the group.
//   - card: the local address of the network card for a multicast group. It is empty if the operating system must select the card.
//   - size: the size of the buffers of the operating system.
func OpenSocket(ctx context.Context, address avformat.Address, listens bool, card string, size int) (*net.UDPConn, netip.AddrPort, error) {
	o := new(udpOptions)
	o.read(avutil.NewOptions(nil))
	o.localAddress = card
	direction := avformat.ForWriting
	if listens {
		direction = avformat.ForReading
	}
	d, err := newDatagrams(address, o, &avformat.Access{Direction: direction, Context: ctx, Warn: func(string) {}})
	if err != nil {
		return nil, netip.AddrPort{}, err
	}
	d.guard.release() // The caller can use the socket after the end of the context.
	// The operating system can have a lower limit, thus an error is not important.
	d.conn.SetReadBuffer(size)
	d.conn.SetWriteBuffer(size)
	return d.conn, d.target, nil
}

// Leftover keeps the part of a packet that is too large for the buffer of the reader.
type Leftover struct{ data []byte }

// Read copies the next data to the reader.
//
// Parameters:
//   - p: the buffer of the reader.
//   - receive: waits for a packet, and gives it to the function deliver. It is only necessary if there is no data from the last packet.
func (l *Leftover) Read(p []byte, receive func(deliver func(packet []byte)) error) (n int, err error) {
	if len(l.data) > 0 {
		n = copy(p, l.data)
		l.data = l.data[n:]
		return n, nil
	}
	err = receive(func(packet []byte) {
		n = copy(p, packet)
		l.data = append(l.data[:0], packet[n:]...)
	})
	return n, err
}
