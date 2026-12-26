// The messages of STUN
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

package webrtc

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"encoding/binary"
	"hash/crc32"
	"net/netip"
)

// These are the types of the messages. Refer to RFC 8489.
const (
	bindingRequest = 0x0001
	bindingAnswer  = 0x0101
)

// These are the types of the attributes.
const (
	userAttribute        = 0x0006
	proofAttribute       = 0x0008
	addressAttribute     = 0x0020 // The address from which the request came.
	priorityAttribute    = 0x0024
	useAttribute         = 0x0025 // The sender uses this pair of addresses.
	controllingAttribute = 0x802A
	fingerprintAttribute = 0x8028
)

const (
	stunHeader      = 20
	stunCookie      = 0x2112A442
	fingerprintMask = 0x5354554E
	proofSize       = sha1.Size
)

// transaction is the number that a request and its answer have in common.
type transaction [12]byte

// newTransaction returns a random number.
func newTransaction() (t transaction) {
	rand.Read(t[:])
	return t
}

// stunMessage is a message that arrived.
type stunMessage struct {
	kind   int
	number transaction
	data   []byte // The full message.
	proof  int    // The position of the attribute with the proof, or zero.
	user   string
}

// appendAttribute adds an attribute to a message.
//
// Parameters:
//   - b: the message.
//   - kind: the type of the attribute.
//   - value: the value.
func appendAttribute(b []byte, kind uint16, value []byte) []byte {
	b = binary.BigEndian.AppendUint16(b, kind)
	b = binary.BigEndian.AppendUint16(b, uint16(len(value)))
	b = append(b, value...)
	for len(b)%4 != 0 {
		b = append(b, 0)
	}
	return b
}

// newMessage starts a message.
//
// Parameters:
//   - kind: the type of the message.
//   - number: the number of the request.
func newMessage(kind uint16, number transaction) []byte {
	b := binary.BigEndian.AppendUint32(binary.BigEndian.AppendUint16(nil, kind), 0)[:4]
	return append(binary.BigEndian.AppendUint32(b, stunCookie), number[:]...)
}

// setSize writes the size of a message.
//
// Parameters:
//   - b: the message.
//   - more: the number of bytes that the caller adds later.
func setSize(b []byte, more int) {
	binary.BigEndian.PutUint16(b[2:], uint16(len(b)+more-stunHeader))
}

// proofOf calculates the proof that the sender knows the password.
//
// Parameters:
//   - b: the message before the attribute with the proof. Its size must include this attribute.
//   - password: the password.
func proofOf(b []byte, password string) []byte {
	h := hmac.New(sha1.New, []byte(password))
	h.Write(b)
	return h.Sum(nil)
}

// finishMessage adds the last attributes.
//
// Parameters:
//   - b: the message.
//   - password: the password of the receiver of a request, or of the sender of an answer.
func finishMessage(b []byte, password string) []byte {
	const attributeHeader, checksumSize = 4, 4
	setSize(b, attributeHeader+proofSize)
	b = appendAttribute(b, proofAttribute, proofOf(b, password))
	setSize(b, attributeHeader+checksumSize)
	return appendAttribute(b, fingerprintAttribute, binary.BigEndian.AppendUint32(nil, crc32.ChecksumIEEE(b)^fingerprintMask))
}

// maskedAddress returns the value of the attribute with an address. The mask prevents that a router changes the address.
//
// Parameters:
//   - address: the address.
//   - number: the number of the request.
func maskedAddress(address netip.AddrPort, number transaction) []byte {
	family, ip := byte(1), address.Addr().Unmap().AsSlice()
	if len(ip) > 4 {
		family = 2
	}
	mask := append(binary.BigEndian.AppendUint32(nil, stunCookie), number[:]...)
	b := binary.BigEndian.AppendUint16([]byte{0, family}, address.Port()^stunCookie>>16)
	for i, value := range ip {
		b = append(b, value^mask[i])
	}
	return b
}

// isMessage tells if a packet belongs to STUN. Refer to RFC 7983.
//
// Parameters:
//   - packet: the packet.
func isMessage(packet []byte) bool {
	return len(packet) >= stunHeader && packet[0] < 4 && binary.BigEndian.Uint32(packet[4:]) == stunCookie
}

// readMessage reads a message. The second result is false if the message is not correct.
//
// Parameters:
//   - packet: a packet for which [isMessage] is true.
func readMessage(packet []byte) (m stunMessage, correct bool) {
	m = stunMessage{kind: int(binary.BigEndian.Uint16(packet)), number: transaction(packet[8:stunHeader]), data: packet}
	if int(binary.BigEndian.Uint16(packet[2:])) != len(packet)-stunHeader {
		return m, false
	}
	for at := stunHeader; at < len(packet); {
		if len(packet)-at < 4 {
			return m, false
		}
		kind, size := binary.BigEndian.Uint16(packet[at:]), int(binary.BigEndian.Uint16(packet[at+2:]))
		if size > len(packet)-at-4 {
			return m, false
		}
		value := packet[at+4 : at+4+size]
		switch kind {
		case userAttribute:
			m.user = string(value)
		case proofAttribute:
			if size != proofSize {
				return m, false
			}
			m.proof = at
			return m, true // The proof does not include the attributes after it.
		}
		at += 4 + (size+3)&^3
	}
	return m, true
}

// isFrom tells if the sender of the message knows the password.
//
// Parameters:
//   - password: the password.
func (m *stunMessage) isFrom(password string) bool {
	if m.proof == 0 {
		return false
	}
	b := append([]byte(nil), m.data[:m.proof]...)
	setSize(b, 4+proofSize)
	return hmac.Equal(m.data[m.proof+4:m.proof+4+proofSize], proofOf(b, password))
}
