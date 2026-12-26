// RTP packetization of H.264 and HEVC
// Copyright (c) 2008 Luca Abeni
// Copyright (c) 2014 Tim Walker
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

// Ported to Go from libavformat/rtpenc_h264_hevc.c in FFmpeg 9.1.

package rtp

import (
	"encoding/binary"
	"fmt"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/nal"
)

// nalPacker sends the NAL units of H.264 (RFC 6184) and HEVC (RFC 7798). It puts small units in one packet, and divides large units.
type nalPacker struct {
	immediate
	*muxer
	sizeBytes int    // The number of bytes in the size before each unit, or zero if there are start codes.
	group     []byte // The header of a payload with some units.
	header    int    // The size of the header of a unit.
	alone     bool   // Each unit has its own packet.
	count     int    // The number of units that wait in the buffer.
}

// newNALPacker makes a [nalPacker].
//
// Parameters:
//   - m: the muxer.
func newNALPacker(m *muxer) (packer, error) {
	n := &nalPacker{muxer: m, group: []byte{24}, header: 1, alone: m.flags&singleNALUnits != 0}
	position := 4 // The position in the extradata of the byte with the size.
	if m.stream.ID == avcodec.HEVC {
		*n = nalPacker{muxer: m, group: []byte{48 << 1, 1}, header: 2}
		position = 21
	}
	if extradata := m.stream.Extradata; len(extradata) > position && extradata[0] == 1 {
		n.sizeBytes = int(extradata[position]&3) + 1
	}
	return n, nil
}

// pack implements [packer].
func (n *nalPacker) pack(p *avcodec.Packet) error {
	n.time = n.now
	units := nal.Units(p.Data)
	if n.sizeBytes > 0 {
		units = nal.SizedUnits(p.Data, n.sizeBytes)
	}
	// The last packet needs the marker. Thus send each unit only after the next one is known.
	var unit []byte
	for next := range units {
		if len(unit) > 0 {
			if err := n.add(unit, false); err != nil {
				return err
			}
		}
		unit = next
	}
	if len(unit) > 0 {
		if err := n.add(unit, true); err != nil {
			return err
		}
	}
	n.sendGroup(true)
	return nil
}

// add sends a unit or puts it in the buffer.
//
// Parameters:
//   - unit: the unit.
//   - last: true for the last unit of a frame.
func (n *nalPacker) add(unit []byte, last bool) error {
	if len(unit) > n.limit {
		n.sendGroup(false)
		return n.divide(unit, last)
	}
	if len(n.buffer)+2+len(unit) > n.limit {
		n.sendGroup(false)
	}
	if n.alone || len(n.buffer)+2+n.header+len(unit) > n.limit {
		n.sendGroup(false)
		n.send(unit, last)
		return nil
	}
	if len(n.buffer) == 0 {
		n.buffer = append(n.buffer, n.group...)
	}
	n.buffer = append(binary.BigEndian.AppendUint16(n.buffer, uint16(len(unit))), unit...)
	n.count++
	return nil
}

// sendGroup sends the units in the buffer.
//
// Parameters:
//   - last: true for the end of a frame.
func (n *nalPacker) sendGroup(last bool) {
	switch n.count {
	case 0:
		return
	case 1:
		n.send(n.buffer[len(n.group)+2:], last) // One unit does not need the header of a group.
	default:
		n.send(n.buffer, last)
	}
	n.buffer, n.count = n.buffer[:0], 0
}

// divide sends a large unit in some packets.
//
// Parameters:
//   - unit: the unit.
//   - last: true for the last unit of a frame.
func (n *nalPacker) divide(unit []byte, last bool) error {
	if n.alone {
		return fmt.Errorf("a NAL unit of %d bytes is too large for a packet: use the encoder option -slice-max-size %d", len(unit), n.limit)
	}
	const isStart, isEnd = 0x80, 0x40
	header := []byte{28 | unit[0]&0x60, unit[0] & 0x1F}
	if n.header == 2 {
		header = []byte{49 << 1, 1, unit[0] >> 1 & 0x3F}
	}
	kind := len(header) - 1
	header[kind] |= isStart
	n.pieces(header, unit[n.header:], func(payload []byte, end bool) {
		if end {
			payload[kind] |= isEnd
		}
		n.send(payload, end && last)
		header[kind] &^= isStart
	})
	return nil
}
