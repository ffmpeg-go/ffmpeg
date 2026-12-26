// The parser for DVB subtitles
// Copyright (c) 2005 Ian Caulfield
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

// Ported to Go from libavcodec/dvbsub_parser.c in FFmpeg 9.1.

// Package dvbsub finds the pages in DVB subtitles.
package dvbsub

import (
	"encoding/binary"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// These are the values in a packet of subtitles.
const (
	segmentStart  = 0x0F
	segmentHeader = 6
	dataID        = 0x20 // The first byte of a packet. A stream number, which is zero, comes after it.
	mostBytes     = 1 << 16
)

func init() {
	avcodec.RegisterParser(&avcodec.ParserDescriptor{
		Name: "dvbsub", Codecs: []avcodec.ID{avcodec.DVBSubtitle}, New: func() avcodec.FrameParser { return &parser{} },
	})
}

// parser removes the header of each packet, and keeps the segments that are not complete until their other bytes come.
type parser struct {
	buffer   []byte
	returned int  // The number of bytes in the buffer that the last call returned.
	inPacket bool // The bytes belong to a packet with a correct header.
}

// Parse implements [avcodec.FrameParser]. It returns the data as it is if it does not contain a full segment.
func (d *parser) Parse(p *avcodec.Parser, _ *avcodec.Parameters, data []byte) ([]byte, int) {
	used := len(data)
	rest := data
	if p.PTS != p.LastPTS && p.PTS != avutil.NoTimestamp { // This is a new packet.
		d.buffer, d.returned = d.buffer[:0], 0
		if len(data) < 2 || data[0] != dataID || data[1] != 0 {
			return data, used
		}
		rest, d.inPacket = data[2:], true
	} else {
		d.buffer = d.buffer[:copy(d.buffer, d.buffer[d.returned:])]
		d.returned = 0
	}
	if !d.inPacket || len(d.buffer)+len(rest) > mostBytes {
		return data, used
	}
	d.buffer = append(d.buffer, rest...)

	size := 0 // The number of bytes in full segments.
	for size < len(d.buffer) {
		next := d.buffer[size:]
		if next[0] != segmentStart {
			// This is the end of the packet, or the packet is damaged.
			d.buffer, d.inPacket = d.buffer[:size], false
			break
		}
		if len(next) < segmentHeader {
			break
		}
		length := segmentHeader + int(binary.BigEndian.Uint16(next[4:]))
		if length > len(next) {
			break
		}
		size += length
	}
	if p.PTS == avutil.NoTimestamp {
		p.PTS = p.LastPTS
	}
	if size == 0 {
		return data, used
	}
	d.returned = size
	return d.buffer[:size], used
}
