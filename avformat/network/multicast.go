// Multicast groups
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

// Ported to Go from libavformat/udp.c in FFmpeg 9.1.

package network

import (
	"net"
	"net/netip"

	"golang.org/x/net/ipv4"
	"golang.org/x/net/ipv6"
)

// groupReader receives the packets of one multicast group.
type groupReader interface {
	// read gets the next packet.
	//
	// Parameters:
	//   - buffer: gets the packet.
	//
	// The second result is the address of the sender.
	read(buffer []byte) (int, netip.AddrPort, error)
}

// group is a socket that can use multicast. There is one type for each version of IP.
type group interface {
	groupReader

	JoinGroup(card *net.Interface, group net.Addr) error
	JoinSourceSpecificGroup(card *net.Interface, group, source net.Addr) error
	ExcludeSourceSpecificGroup(card *net.Interface, group, source net.Addr) error

	// selectGroup prepares read. The socket also receives packets for other groups with the same port, if a different
	// program joined them. Thus read must examine the address of each packet.
	selectGroup(ip net.IP) error

	setCard(card *net.Interface) error // It selects the network card for the output.
	setLifetime(hops int) error
	setClass(class int) error
}

// member finds the packets of a group.
type member struct{ ip net.IP }

// accepts tells if a packet is for the group.
//
// Parameters:
//   - destination: the address in the packet, or nil if the operating system does not supply it.
func (m *member) accepts(destination net.IP) bool {
	return destination == nil || destination.Equal(m.ip)
}

// portOf changes an address of the package net to the type that has no pointers.
//
// Parameters:
//   - a: the address of a UDP packet.
func portOf(a net.Addr) netip.AddrPort {
	if u, ok := a.(*net.UDPAddr); ok {
		return u.AddrPort()
	}
	return netip.AddrPort{}
}

// group4 is a socket for IPv4.
type group4 struct {
	*ipv4.PacketConn
	member
}

// selectGroup implements [group].
func (g *group4) selectGroup(ip net.IP) error {
	g.ip = ip
	g.SetControlMessage(ipv4.FlagDst, true) // Some operating systems do not have this function.
	return nil
}

// read implements [groupReader].
func (g *group4) read(buffer []byte) (int, netip.AddrPort, error) {
	for {
		n, info, source, err := g.ReadFrom(buffer)
		if err != nil || info == nil || g.accepts(info.Dst) {
			return n, portOf(source), err
		}
	}
}

// setCard implements [group].
func (g *group4) setCard(card *net.Interface) error { return g.SetMulticastInterface(card) }

// setLifetime implements [group].
func (g *group4) setLifetime(hops int) error { return g.SetMulticastTTL(hops) }

// setClass implements [group].
func (g *group4) setClass(class int) error { return g.SetTOS(class) }

// group6 is a socket for IPv6.
type group6 struct {
	*ipv6.PacketConn
	member
}

// selectGroup implements [group].
func (g *group6) selectGroup(ip net.IP) error {
	g.ip = ip
	g.SetControlMessage(ipv6.FlagDst, true) // Some operating systems do not have this function.
	return nil
}

// read implements [groupReader].
func (g *group6) read(buffer []byte) (int, netip.AddrPort, error) {
	for {
		n, info, source, err := g.ReadFrom(buffer)
		if err != nil || info == nil || g.accepts(info.Dst) {
			return n, portOf(source), err
		}
	}
}

// setCard implements [group].
func (g *group6) setCard(card *net.Interface) error { return g.SetMulticastInterface(card) }

// setLifetime implements [group].
func (g *group6) setLifetime(hops int) error { return g.SetMulticastHopLimit(hops) }

// setClass implements [group].
func (g *group6) setClass(class int) error { return g.SetTrafficClass(class) }
