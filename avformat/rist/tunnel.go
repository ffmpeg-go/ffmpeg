// The two methods to put RIST in UDP packets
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

package rist

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"net"
	"net/netip"
)

// tunnel puts the packets of the protocol in UDP packets. Each profile of RIST has its own method.
type tunnel interface {
	// receive returns the packet of RTP or RTCP in a UDP packet. It is empty if the UDP packet has only information about the tunnel.
	//
	// Parameters:
	//   - b: the UDP packet. The function can change it.
	//   - find: returns the program that sent the packet. The function calls it only if the packet is correct.
	receive(b []byte, find func() *peer) []byte

	// send sends a packet to a program.
	//
	// Parameters:
	//   - to: the program.
	//   - b: the packet of RTP or RTCP.
	//   - isControl: true for RTCP.
	send(to *peer, b []byte, isControl bool)

	// keepAlive tells a program that the connection is open.
	//
	// Parameters:
	//   - to: the program.
	keepAlive(to *peer)

	// close closes the sockets.
	close() error
}

// simpleTunnel is the simple profile. The packets of RTP and of RTCP have different ports.
type simpleTunnel struct{ data, control *net.UDPConn }

// receive implements [tunnel].
func (s *simpleTunnel) receive(b []byte, find func() *peer) []byte {
	if isRTP(b) && isControl(b) {
		find() // The address of the data is different, and no packets go to it.
	}
	return b
}

// send implements [tunnel].
func (s *simpleTunnel) send(to *peer, b []byte, isControl bool) {
	if isControl {
		s.control.WriteToUDPAddrPort(b, to.address)
	} else {
		s.data.WriteToUDPAddrPort(b, netip.AddrPortFrom(to.address.Addr(), to.address.Port()-1))
	}
}

// keepAlive implements [tunnel]. The reports are sufficient for this profile.
func (s *simpleTunnel) keepAlive(*peer) {}

// close implements [tunnel].
func (s *simpleTunnel) close() error {
	s.control.Close()
	return s.data.Close()
}

// These are the parts of the header of the main profile, which is a header of GRE (generic routing encapsulation).
const (
	hasChecksum = 0x80
	hasNonce    = 0x20
	hasNumber   = 0x10
	hasLongKey  = 0x40 // The key has 256 bits, and not 128 bits.

	tunnelHeaderSize  = 4
	portsSize         = 4
	oldestVersion     = 1
	newestVersion     = 2
	versionShift      = 3
	kindReduced       = 0x88B6 // RTP or RTCP after the ports.
	kindKeepAlive     = 0x88B5
	kindForum         = 0xCCE0 // Version 2 has only this type. The subtype shows the contents.
	subtypeReduced    = 0
	subtypeKeepAlive  = 0x8000
	usualSourcePort   = 1971
	largestTunnelSize = 32 // The size of all headers of the tunnel.
)

// mainTunnel is the main profile. All packets have the same port, and a password can protect them.
type mainTunnel struct {
	conn       *net.UDPConn
	port       uint16 // The virtual port of the data. The next port is for RTCP.
	number     uint32 // The number of the next packet.
	out        *lock  // It is nil if there is no password.
	in         [2]*lock
	keepAlives []byte
	buffer     []byte
}

// newMainTunnel makes a tunnel.
//
// Parameters:
//   - conn: the socket.
//   - o: the options.
func newMainTunnel(conn *net.UDPConn, o *options) *mainTunnel {
	const removesNull, bonds, reduced = 1 << 0, 1 << 5, 1 << 5
	t := &mainTunnel{conn: conn, port: uint16(o.port)}
	if o.keySize > 0 {
		t.out = &lock{password: o.password, size: o.keySize, limit: o.keyRotation}
	}
	// The identifier has the form of a network address. The bit 2 shows that it does not belong to a real network card.
	const identifierSize, localBit = 6, 2
	t.keepAlives = make([]byte, identifierSize, identifierSize+2)
	rand.Read(t.keepAlives)
	t.keepAlives[0] = t.keepAlives[0]&^1 | localBit
	t.keepAlives = append(t.keepAlives, removesNull|bonds, reduced)
	return t
}

// receive implements [tunnel].
func (t *mainTunnel) receive(b []byte, find func() *peer) []byte {
	const versionBits, notUsed, notPermitted, fieldSize = 7, 0x40, 7, 4
	if len(b) < tunnelHeaderSize || b[0]&notUsed != 0 || b[1]&notPermitted != 0 {
		return nil
	}
	flags, long := b[0], b[1]&hasLongKey != 0
	version := b[1] >> versionShift & versionBits
	kind, rest := int(binary.BigEndian.Uint16(b[2:])), b[tunnelHeaderSize:]
	field := func(flag byte) []byte {
		if flags&flag == 0 || len(rest) < fieldSize {
			return nil
		}
		f := rest[:fieldSize]
		rest = rest[fieldSize:]
		return f
	}
	field(hasChecksum)
	nonce, number := field(hasNonce), field(hasNumber)
	if (t.out != nil) != (nonce != nil) || nonce != nil && number == nil {
		return nil // Only one of the two programs has a password.
	}
	if nonce != nil {
		t.open(nonce, long).apply(rest, number, version)
	}
	if kind == kindForum {
		if len(rest) < fieldSize || binary.BigEndian.Uint16(rest) != 0 {
			return nil
		}
		switch binary.BigEndian.Uint16(rest[2:]) {
		case subtypeReduced:
			kind = kindReduced
		case subtypeKeepAlive:
			kind = kindKeepAlive
		default:
			return nil
		}
		rest = rest[fieldSize:]
	}
	if kind == kindReduced && len(rest) > portsSize && isRTP(rest[portsSize:]) {
		rest = rest[portsSize:]
	} else if kind == kindKeepAlive && len(rest) >= len(t.keepAlives) {
		rest = nil
	} else {
		return nil // The password is not correct, or the type is unknown.
	}
	if p := find(); p != nil {
		p.version = max(p.version, min(version, newestVersion))
	}
	return rest
}

// open returns the key for a packet that arrived. It keeps the last two keys, because the first packets with a new key can overtake the last
// packets with the old key.
//
// Parameters:
//   - nonce: the random value in the packet.
//   - isLong: true for a key with 256 bits.
func (t *mainTunnel) open(nonce []byte, isLong bool) *lock {
	const shortKey, longKey = 128, 256
	size := shortKey
	if isLong {
		size = longKey
	}
	for _, l := range t.in {
		if l != nil && l.size == size && string(l.nonce[:]) == string(nonce) {
			return l
		}
	}
	l := &lock{password: t.out.password, size: size}
	l.set(nonce)
	t.in[1], t.in[0] = t.in[0], l
	return l
}

// send implements [tunnel].
func (t *mainTunnel) send(to *peer, b []byte, isControl bool) {
	port := t.port
	if isControl {
		port++
	}
	ports := binary.BigEndian.AppendUint16(binary.BigEndian.AppendUint16(nil, usualSourcePort), port)
	t.write(to, to.version, kindReduced, subtypeReduced, ports, b)
}

// keepAlive implements [tunnel]. A program that did not answer yet gets a packet of each version.
func (t *mainTunnel) keepAlive(to *peer) {
	for v := to.version; v <= newestVersion; v++ {
		t.write(to, v, kindKeepAlive, subtypeKeepAlive, nil, t.keepAlives)
		if !to.last.IsZero() {
			break
		}
	}
}

// write sends a UDP packet.
//
// Parameters:
//   - to: the program.
//   - version: the version of the tunnel.
//   - kind: the type for the first version.
//   - subtype: the subtype for the second version.
//   - before, b: the contents.
func (t *mainTunnel) write(to *peer, version byte, kind, subtype uint16, before, b []byte) {
	flags, second := byte(hasNumber), version<<versionShift
	if t.out != nil {
		flags |= hasNonce
		if t.out.size == 256 {
			second |= hasLongKey
		}
	}
	if version >= newestVersion {
		kind = kindForum
	}
	p := binary.BigEndian.AppendUint16(append(t.buffer[:0], flags, second), kind)
	if t.out != nil {
		t.out.prepare(t.number)
		p = append(p, t.out.nonce[:]...)
	}
	p = binary.BigEndian.AppendUint32(p, t.number)
	contents := len(p)
	if version >= newestVersion {
		p = binary.BigEndian.AppendUint16(append(p, 0, 0), subtype)
	}
	p = append(append(p, before...), b...)
	if t.out != nil {
		t.out.apply(p[contents:], p[contents-4:contents], version)
	}
	t.number++
	t.buffer = p
	t.conn.WriteToUDPAddrPort(p, to.address) // The protocol sends lost packets again, thus an error is not important.
}

// close implements [tunnel].
func (t *mainTunnel) close() error { return t.conn.Close() }

// lock encrypts and decrypts packets with AES. The key comes from the password and from a random value, the nonce.
type lock struct {
	password string
	size     int // In bits.
	limit    int // The number of packets with one key, or zero if there is no limit.
	count    int // The number of packets that used the key.
	nonce    [4]byte
	block    cipher.Block
}

// set calculates the key.
//
// Parameters:
//   - nonce: the random value.
func (l *lock) set(nonce []byte) {
	const rounds, bitsInByte = 1024, 8
	copy(l.nonce[:], nonce)
	key, err := pbkdf2.Key(sha256.New, l.password, l.nonce[:], rounds, l.size/bitsInByte)
	if err == nil {
		l.block, err = aes.NewCipher(key)
	}
	if err != nil {
		panic(err) // The options have a correct size, thus this is not possible.
	}
	l.count = 0
}

// prepare makes a new key if it is necessary. Two packets with the same number must not have the same key.
//
// Parameters:
//   - number: the number of the next packet.
func (l *lock) prepare(number uint32) {
	const oddBit = 0x80 // It shows the second password of a different method, which this program does not have.
	if l.block == nil || number == 0 || l.limit > 0 && l.count >= l.limit {
		var nonce [4]byte
		for nonce[3] == 0 || nonce == l.nonce {
			rand.Read(nonce[:])
			nonce[0] &^= oddBit
		}
		l.set(nonce[:])
	}
	l.count++
}

// apply encrypts or decrypts a packet.
//
// Parameters:
//   - b: the contents of the packet.
//   - number: the bytes of the number of the packet.
//   - version: the version of the tunnel. The oldest programs have the number at a different position.
func (l *lock) apply(b, number []byte, version byte) {
	var counter [aes.BlockSize]byte
	if version >= oldestVersion {
		copy(counter[:], number)
	} else {
		copy(counter[aes.BlockSize-len(number):], number)
	}
	cipher.NewCTR(l.block, counter[:]).XORKeyStream(b, b)
}
