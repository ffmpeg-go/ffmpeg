// The packets of RIST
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
	"bytes"
	"encoding/binary"
	"math"
	"math/bits"
	"time"
)

// These are the parts of the header of a data packet, which is a packet of RTP.
const (
	rtpVersion     = 0x80
	rtpHeaderSize  = 12
	sourcePosition = 8 // The number of the stream.
	padding        = 0x20
	extension      = 0x10
	againBit       = 1 // The number of a stream is even. It is odd in a packet that the sender sends again.
	streamPayload  = 33
	clock          = 90000
)

// appendData appends a data packet.
//
// Parameters:
//   - to: the memory.
//   - flow: the number of the stream.
//   - number: the number of the packet.
//   - stamp: the time of the data.
//   - data: the data.
func appendData(to []byte, flow uint32, number uint16, stamp uint32, data []byte) []byte {
	to = binary.BigEndian.AppendUint16(append(to, rtpVersion, streamPayload), number)
	return append(binary.BigEndian.AppendUint32(binary.BigEndian.AppendUint32(to, stamp), flow), data...)
}

// dataPacket is a data packet that arrived.
type dataPacket struct {
	flow    uint32
	number  uint16
	stamp   uint32 // The time of the data in units of the clock.
	isAgain bool   // The sender sent the packet again.
	data    []byte
}

// parseData reads a data packet.
//
// Parameters:
//   - b: the packet, with a header that [isRTP] examined.
func parseData(b []byte) (p dataPacket, valid bool) {
	const mostSources, wordSize, nullMark, hasNull = 15, 4, "RI", 0x80
	p = dataPacket{
		flow: binary.BigEndian.Uint32(b[sourcePosition:]) &^ againBit, number: binary.BigEndian.Uint16(b[2:]),
		stamp: binary.BigEndian.Uint32(b[4:]), isAgain: b[sourcePosition+3]&againBit != 0,
	}
	rest := b[rtpHeaderSize:]
	if b[0]&padding != 0 {
		size := int(b[len(b)-1])
		if size > len(rest) {
			return p, false
		}
		rest = rest[:len(rest)-size]
	}
	if sources := int(b[0]&mostSources) * wordSize; sources <= len(rest) {
		rest = rest[sources:]
	} else {
		return p, false
	}
	if b[0]&extension == 0 {
		p.data = rest
		return p, true
	}
	if len(rest) < wordSize {
		return p, false
	}
	size := wordSize + int(binary.BigEndian.Uint16(rest[2:]))*wordSize
	if size > len(rest) {
		return p, false
	}
	p.data = rest[size:]
	if size == 2*wordSize && string(rest[:2]) == nullMark && rest[4]&hasNull != 0 {
		p.data = restoreNull(p.data, rest[5])
	}
	return p, true
}

// restoreNull adds the empty packets of MPEG-TS that the sender removed.
//
// Parameters:
//   - data: the other packets.
//   - positions: the lower 7 bits show the positions of the empty packets. The highest bit is 1 if the packets have 204 bytes.
func restoreNull(data []byte, positions byte) []byte {
	const usualSize, longSize, longBit, firstBit = 188, 204, 0x80, 0x40
	size := usualSize
	if positions&longBit != 0 {
		size = longSize
	}
	positions &^= longBit
	if positions == 0 {
		return data
	}
	empty := append([]byte{0x47, 0x1F, 0xFF, 0x10}, bytes.Repeat([]byte{0xFF}, size-4)...)
	var full []byte
	for count := len(data)/size + bits.OnesCount8(positions); count > 0; count-- {
		if positions&firstBit != 0 {
			full = append(full, empty...)
		} else if len(data) >= size {
			full, data = append(full, data[:size]...), data[size:]
		}
		positions <<= 1
	}
	return append(full, data...)
}

// These are the types of the messages of the control protocol, RTCP.
const (
	senderReport   = 200
	receiverReport = 201
	description    = 202
	farewell       = 203
	special        = 204 // A message that only RIST has. The subtype shows its function.
	lostBits       = 205

	lostRanges  = 0
	echoRequest = 2
	echoAnswer  = 3

	specialName       = 0x52495354 // "RIST"
	messageHeaderSize = 8
)

// isControl tells if a packet has messages, and not data.
//
// Parameters:
//   - b: the packet.
func isControl(b []byte) bool {
	const first, last = 72, 77
	kind := b[1] & 0x7F
	return kind >= first && kind <= last
}

// isRTP tells if a packet has the header of RTP or RTCP.
//
// Parameters:
//   - b: the packet.
func isRTP(b []byte) bool {
	const versionBits = 0xC0
	return len(b) >= messageHeaderSize && b[0]&versionBits == rtpVersion && (isControl(b) || len(b) >= rtpHeaderSize)
}

// appendMessage appends a message.
//
// Parameters:
//   - to: the memory.
//   - kind, subtype: the type.
//   - source: the number of the program that sends the message, or of the stream.
//   - body: the other values.
func appendMessage(to []byte, kind, subtype byte, source uint32, body ...uint32) []byte {
	to = binary.BigEndian.AppendUint16(append(to, rtpVersion|subtype, kind), uint16(1+len(body)))
	to = binary.BigEndian.AppendUint32(to, source)
	for _, v := range body {
		to = binary.BigEndian.AppendUint32(to, v)
	}
	return to
}

// appendName appends the message with the name of the program.
//
// Parameters:
//   - to: the memory.
//   - source: the number of the stream.
//   - name: the name.
func appendName(to []byte, source uint32, name string) []byte {
	const oneSource, nameItem, longest, wordSize = 1, 1, 255, 4
	name = name[:min(len(name), longest)]
	start := len(to)
	to = append(append(appendMessage(to, description, oneSource, source), nameItem, byte(len(name))), name...)
	to = append(to, 0) // The end of the list.
	for (len(to)-start)%wordSize != 0 {
		to = append(to, 0)
	}
	binary.BigEndian.PutUint16(to[start+2:], uint16((len(to)-start)/wordSize-1))
	return to
}

// eachMessage calls a function for each message in a packet. The packet is not correct if a message is longer than the packet.
//
// Parameters:
//   - b: the packet.
//   - f: gets the type, the number of the source, and the bytes after it.
func eachMessage(b []byte, f func(kind, subtype byte, source uint32, body []byte)) {
	const wordSize, subtypeBits, versionBits = 4, 0x1F, 0xC0
	for len(b) >= messageHeaderSize && b[0]&versionBits == rtpVersion {
		size := (1 + int(binary.BigEndian.Uint16(b[2:]))) * wordSize
		if size > len(b) || size < messageHeaderSize {
			return
		}
		f(b[1], b[0]&subtypeBits, binary.BigEndian.Uint32(b[4:]), b[messageHeaderSize:size])
		b = b[size:]
	}
}

// eachLost calls a function for each packet that the receiver asks for.
//
// Parameters:
//   - b: the body of a message with the type special or lostBits, after its first 4 bytes.
//   - hasBits: true if each item has the bits for 16 packets, and false if it has the number of packets.
//   - f: gets the number of a packet.
func eachLost(b []byte, hasBits bool, f func(number uint16)) {
	const itemSize = 4
	for ; len(b) >= itemSize; b = b[itemSize:] {
		number, more := binary.BigEndian.Uint16(b), binary.BigEndian.Uint16(b[2:])
		f(number)
		if !hasBits {
			for i := range more {
				f(number + 1 + i)
			}
			continue
		}
		for i := uint16(1); more != 0; more >>= 1 {
			if more&1 != 0 {
				f(number + i)
			}
			i++
		}
	}
}

// networkTime returns a time in the format of the network time protocol: seconds since 1900 with a fraction of 32 bits.
//
// Parameters:
//   - t: the time.
func networkTime(t time.Time) uint64 {
	const from1900To1970 = 2208988800
	return uint64(t.Unix()+from1900To1970)<<32 | uint64(t.Nanosecond())<<32/uint64(time.Second)
}

// shortDuration converts the time between two moments. The unit is 1/65536 second.
//
// Parameters:
//   - units: the number of units.
func shortDuration(units uint32) time.Duration { return time.Duration(units) * time.Second >> 16 }

// shortUnits is the opposite of [shortDuration].
//
// Parameters:
//   - d: the duration.
func shortUnits(d time.Duration) uint32 {
	return uint32(min(max(d, 0)<<16/time.Second, math.MaxUint32))
}
