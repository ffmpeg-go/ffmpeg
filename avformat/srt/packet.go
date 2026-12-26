// The packets of SRT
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
	"encoding/binary"
	"errors"
)

// These are the sizes of the headers.
const (
	headerSize      = 16
	largestMessage  = 1500 // The usual limit of Ethernet, with the headers of IP and UDP.
	networkHeaders  = 28   // The headers of IP version 4 and of UDP.
	usualPayload    = 7 * 188
	largestPayload  = largestMessage - networkHeaders - headerSize
	sequenceNumbers = 1 << 31
	messageNumbers  = 1 << 26
)

// packetType is the type of a control packet.
type packetType uint16

const (
	typeHandshake   packetType = 0
	typeKeepAlive   packetType = 1
	typeAck         packetType = 2 // The receiver has all packets before a number.
	typeLoss        packetType = 3 // Packets are missing.
	typeShutdown    packetType = 5
	typeAckAck      packetType = 6 // The sender received the packet typeAck. The receiver uses it to measure the round trip.
	typeDropRequest packetType = 7 // The sender does not send some packets again.
	typeUser        packetType = 0x7FFF
	typeData        packetType = 0xFFFF // It is not in the packets.
)

// header is the first part of each packet.
type header struct {
	kind    packetType
	subtype uint16
	info    uint32 // For data, the number of the packet. For a control packet, it depends on the type.
	message uint32 // For data, the number of the message and the flags.
	time    uint32 // The time in microseconds since the start of the sender.
	target  uint32 // The number of the socket that gets the packet.
}

// These are the flags in the field message.
const (
	isFirst       = 1 << 31 // The packet starts a message.
	isLast        = 1 << 30 // The packet ends a message.
	isOrdered     = 1 << 29
	keyShift      = 27 // The two bits tell which key encrypts the packet.
	isSentAgain   = 1 << 26
	messageMask   = messageNumbers - 1
	controlPacket = 1 << 31
)

// append writes the header.
//
// Parameters:
//   - b: the function adds the header here.
func (h *header) append(b []byte) []byte {
	order := binary.BigEndian
	if h.kind == typeData {
		b = order.AppendUint32(order.AppendUint32(b, h.info), h.message)
	} else {
		b = order.AppendUint32(order.AppendUint32(b, controlPacket|uint32(h.kind)<<16|uint32(h.subtype)), h.info)
	}
	return order.AppendUint32(order.AppendUint32(b, h.time), h.target)
}

// parse reads a packet. The last result is false if the packet is too short.
//
// Parameters:
//   - b: the packet.
func parse(b []byte) (h header, contents []byte, valid bool) {
	if len(b) < headerSize {
		return h, nil, false
	}
	order := binary.BigEndian
	first, second := order.Uint32(b), order.Uint32(b[4:])
	h = header{kind: typeData, info: first, message: second, time: order.Uint32(b[8:]), target: order.Uint32(b[12:])}
	if first&controlPacket != 0 {
		h.kind, h.subtype, h.info, h.message = packetType(first>>16&0x7FFF), uint16(first), second, 0
	}
	return h, b[headerSize:], true
}

// advance returns the number of a later packet. The numbers have 31 bits, and start at zero after an overflow.
//
// Parameters:
//   - number: the number of a packet.
//   - count: the distance. It can be negative.
func advance(number uint32, count int) uint32 { return (number + uint32(count)) % sequenceNumbers }

// distance returns the number of packets from one number to a different one. It is negative if the second packet is before the first.
//
// Parameters:
//   - from, to: the numbers.
func distance(from, to uint32) int { return int(int32((to-from)<<1) >> 1) }

// span is a range of packet numbers. It includes the last number.
type span struct{ first, last uint32 }

// appendSpans writes the list in a message about missing packets.
//
// Parameters:
//   - b: the function adds the list here.
//   - spans: the ranges.
//   - limit: the largest size of the list in bytes.
func appendSpans(b []byte, spans []span, limit int) []byte {
	const hasNext = 1 << 31 // The next number is the end of the range.
	order := binary.BigEndian
	for _, s := range spans {
		if limit -= 8; limit < 0 {
			break // The next message has the rest.
		}
		if s.first == s.last {
			b = order.AppendUint32(b, s.first)
		} else {
			b = order.AppendUint32(order.AppendUint32(b, s.first|hasNext), s.last)
		}
	}
	return b
}

// parseSpans reads the list in a message about missing packets.
//
// Parameters:
//   - b: the list.
func parseSpans(b []byte) (spans []span) {
	order := binary.BigEndian
	for len(b) >= 4 {
		s := span{first: order.Uint32(b)}
		s.last = s.first
		b = b[4:]
		if s.first >= sequenceNumbers {
			if s.first %= sequenceNumbers; len(b) < 4 {
				break
			}
			s.last = order.Uint32(b) % sequenceNumbers
			b = b[4:]
		}
		spans = append(spans, s)
	}
	return spans
}

// errShort is the error for a message that is not complete.
var errShort = errors.New("a message is too short")
