// Packets of digital captions (CEA-708)
// Copyright (c) 2017 Videolabs, VideoLAN and VLC authors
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

// Ported to Go from modules/codec/cea708.c in VLC 4.0 (development version).

package captions

import "time"

// These are the bits in the first byte of a caption. Each caption has three bytes.
const (
	captionSize     = 3
	captionValid    = 4
	kindMask        = 3
	kindContinue    = 2 // The caption continues a digital packet.
	kindStart       = 3 // The caption starts a digital packet.
	captionInterval = time.Second / 400
)

// maximumPacketSize is the size of the largest digital packet, without the byte with its number.
const maximumPacketSize = 127

// assembler joins captions to digital packets and divides these packets into the blocks of the services.
type assembler struct {
	next     int // The number that the next packet must have, or a negative number if all numbers are correct.
	size     int // The size of the current packet, or zero if there is no packet.
	start    time.Duration
	data     []byte
	services func(service int, start time.Duration, data []byte)
}

// newAssembler makes an assembler.
//
// Parameters:
//   - services: the function that gets each block. It must not keep the data.
func newAssembler(services func(service int, start time.Duration, data []byte)) *assembler {
	return &assembler{next: -1, data: make([]byte, 0, maximumPacketSize+1), services: services}
}

// push adds one caption.
//
// Parameters:
//   - now: the time of the caption.
//   - caption: the three bytes.
func (a *assembler) push(now time.Duration, caption []byte) {
	if caption[0]&captionValid == 0 {
		return
	}
	switch caption[0] & kindMask {
	case kindStart:
		number, isExpected := int(caption[1]>>6), true
		if number != 0 && a.next >= 0 { // An encoder can start again from zero.
			isExpected = number == a.next
		}
		a.next = (number + 1) % 4
		a.size, a.data = 0, a.data[:0]
		if !isExpected { // The start of a command can be in the packet that is missing.
			return
		}
		if a.size = int(caption[1]&63)*2 - 1; a.size < 0 {
			a.size = maximumPacketSize
		}
		a.start, a.data = now, append(a.data, caption[2])
	case kindContinue:
		if a.size == 0 {
			return
		}
		a.data = append(a.data, caption[1], caption[2])
	default: // These are the analog captions.
		return
	}
	if len(a.data) >= a.size {
		a.split(a.data[:a.size])
		a.size = 0
	}
}

// split gives the blocks of a packet to the receiver.
//
// Parameters:
//   - data: the packet without the byte with its number.
func (a *assembler) split(data []byte) {
	const extended = 7 // The number of the service is in the next byte.
	for len(data) >= 2 {
		service, size := int(data[0]>>5), int(data[0]&31)
		data = data[1:]
		if service == extended {
			if service = int(data[0] & 63); service < extended {
				return
			}
			data = data[1:]
		}
		if size == 0 || size > len(data) {
			return
		}
		a.services(service, a.start, data[:size])
		data = data[size:]
	}
}
