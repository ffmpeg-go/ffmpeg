// RTP packetization of AV1
// Copyright (c) 2024 Axis Communications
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

// Ported to Go from libavformat/rtpenc_av1.c in FFmpeg 9.1.

package rtp

import (
	"encoding/binary"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/av1"
)

// av1Packer sends AV1. Refer to the specification "RTP Payload Format For AV1". A payload contains elements. An element is a unit of the
// stream or a part of it.
type av1Packer struct {
	immediate
	*muxer
}

// These are the bits in the first byte of a payload with AV1.
const (
	av1Continues = 0x80 // The first element continues a unit of the packet before.
	av1Continued = 0x40 // The next packet continues the last element.
	av1Count     = 4    // The position of the number of elements. If it is zero, each element has its size.
	av1Starts    = 0x08 // A new sequence starts.
	av1MostCount = 3    // The largest number that fits in the byte.
)

// These are the bits in the header of a unit.
const (
	av1HasLayers = 0x04
	av1HasSize   = 0x02
)

// newAV1Packer makes an [av1Packer].
//
// Parameters:
//   - m: the muxer.
func newAV1Packer(m *muxer) (packer, error) { return &av1Packer{muxer: m}, nil }

// av1Element is a unit in the form for RTP.
type av1Element struct {
	data   []byte
	layers int // The numbers of the layers. The units in one packet must have the same layers.
}

// pack implements [packer].
func (a *av1Packer) pack(p *avcodec.Packet) error {
	starts := false
	var elements []av1Element
	for u, err := range av1.Units(p.Data) {
		if err != nil {
			return err
		}
		switch u.Type {
		case av1.TemporalDelimiter, av1.TileList, av1.Padding:
			continue
		case av1.SequenceHeader:
			starts = starts || p.Key
		}
		// The size of the unit is not necessary, because the element has its size.
		header := []byte{u.Data[0] &^ av1HasSize}
		if header[0]&av1HasLayers != 0 {
			header = append(header, u.Data[1])
		}
		elements = append(elements, av1Element{append(header, u.Payload...), u.Temporal<<2 | u.Spatial})
	}
	a.time = a.now
	flags := byte(0)
	if starts {
		flags = av1Starts
	}
	for len(elements) > 0 {
		chosen, isPart := a.choose(&elements)
		payload := append(a.buffer[:0], flags)
		flags = 0
		if isPart {
			payload[0] |= av1Continued
			flags = av1Continues
		}
		if len(chosen) <= av1MostCount {
			payload[0] |= byte(len(chosen) << av1Count)
		}
		for i, data := range chosen {
			if len(chosen) > av1MostCount || i < len(chosen)-1 {
				payload = binary.AppendUvarint(payload, uint64(len(data)))
			}
			payload = append(payload, data...)
		}
		a.send(payload, len(elements) == 0)
	}
	return nil
}

// choose removes the elements for the next packet from the list. The last one can be only a part of its unit. Then isPart is true, and
// the rest stays in the list.
//
// Parameters:
//   - elements: the elements that wait.
func (a *av1Packer) choose(elements *[]av1Element) (chosen [][]byte, isPart bool) {
	const leastPart = 8 // Do not divide a unit to send fewer bytes than this.
	layers := (*elements)[0].layers
	left := a.limit - 1
	for len(*elements) > 0 {
		next := &(*elements)[0]
		size, room := len(next.data), left
		if len(chosen) >= av1MostCount {
			room -= sizeOfSize(min(size, left)) // The last element needs a size only if there are many.
		}
		if len(chosen) > 0 && (next.layers != layers || room < min(size, leastPart)) {
			break
		}
		if size > room {
			chosen, next.data = append(chosen, next.data[:room]), next.data[room:]
			return chosen, true
		}
		chosen, *elements = append(chosen, next.data), (*elements)[1:]
		left -= sizeOfSize(size) + size
	}
	return chosen, false
}

// sizeOfSize returns the number of bytes that the size of an element uses.
//
// Parameters:
//   - size: the size of the element.
func sizeOfSize(size int) int {
	n := 1
	for ; size >= 0x80; size >>= 7 {
		n++
	}
	return n
}
