// The network socket of an SRT connection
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

package srt

import (
	"errors"
	"net"
	"net/netip"
	"time"

	"golang.org/x/net/ipv4"
	"golang.org/x/net/ipv6"
)

// socket sends packets to one other program.
type socket struct {
	conn    *net.UDPConn
	address netip.AddrPort // The address of the other program.
	id      uint32         // The number of this socket. The other program writes it in its packets.
	start   time.Time      // The time zero of the packets.
}

// openSocket makes a socket.
//
// Parameters:
//   - o: the options.
//   - local: the local address.
//   - address: the address of the other program. It is not valid if the program waits for the other program.
//   - id: the number of the socket.
func openSocket(o *options, local, address netip.AddrPort, id uint32) (*socket, error) {
	network := "udp4"
	if address.Addr().Is6() || local.Addr().Is6() && !address.IsValid() {
		network = "udp6"
	}
	conn, err := net.ListenUDP(network, net.UDPAddrFromAddrPort(local))
	if err != nil {
		return nil, err
	}
	s := &socket{conn: conn, address: address, id: id, start: time.Now()}
	// The operating system can have a lower limit for the buffers, thus an error is not important.
	conn.SetReadBuffer(o.systemReceiveBuffer)
	if o.systemSendBuffer > 0 {
		conn.SetWriteBuffer(o.systemSendBuffer)
	}
	if err := s.setRoute(o, network == "udp6"); err != nil {
		conn.Close()
		return nil, err
	}
	return s, nil
}

// setRoute sets the lifetime and the class of the packets.
//
// Parameters:
//   - o: the options.
//   - isLong: true for IP version 6.
func (s *socket) setRoute(o *options, isLong bool) error {
	set := func(value int, f func(int) error) error {
		if value < 0 {
			return nil
		}
		return f(value)
	}
	if isLong {
		p := ipv6.NewPacketConn(s.conn)
		return errors.Join(set(o.lifetime, p.SetHopLimit), set(o.class, p.SetTrafficClass))
	}
	p := ipv4.NewPacketConn(s.conn)
	return errors.Join(set(o.lifetime, p.SetTTL), set(o.class, p.SetTOS))
}

// receivePacket receives a packet of any program.
//
// Parameters:
//   - buffer: gets the packet.
func (s *socket) receivePacket(buffer []byte) (int, netip.AddrPort, error) {
	n, source, err := s.conn.ReadFromUDPAddrPort(buffer)
	return n, netip.AddrPortFrom(source.Addr().Unmap(), source.Port()), err
}

// write sends a packet. The protocol sends a packet again if the network loses it, thus there is no error.
//
// Parameters:
//   - b: the packet.
func (s *socket) write(b []byte) { s.conn.WriteToUDPAddrPort(b, s.address) }

// close closes the socket.
func (s *socket) close() error { return s.conn.Close() }

// isClosed tells if an error is the result of [socket.close].
//
// Parameters:
//   - err: the error.
func isClosed(err error) bool { return errors.Is(err, net.ErrClosed) }
