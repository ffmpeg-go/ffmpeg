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

// Ported to Go from libavcodec/bsf/truehd_core.c in FFmpeg 9.1.

package mlp

import (
	"encoding/binary"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiodec"
)

func init() {
	avcodec.RegisterBitstreamFilter(&avcodec.BitstreamFilterDescriptor{
		Name: "truehd_core", Codecs: []avcodec.ID{avcodec.TrueHD},
		New: func(format *avcodec.BitstreamFormat, _ *avutil.Options) (avcodec.BitstreamFilter, error) {
			format.Profile = avcodec.Grade{}
			return new(coreFilter), nil
		},
	})
}

// coreSubstreams is the number of substreams that contain the usual channels. The other substream is for Dolby Atmos.
const coreSubstreams = 3

// coreFilter removes the data for Dolby Atmos.
type coreFilter struct {
	substreams int // The number of substreams in the last major header.
}

// Flush implements [avcodec.Flusher].
func (f *coreFilter) Flush() { f.substreams = 0 }

// Filter implements [avcodec.BitstreamFilter].
func (f *coreFilter) Filter(p *avcodec.Packet, emit func(*avcodec.Packet) error) error {
	return avcodec.PacketFilter(f.change).Filter(p, emit)
}

// change removes the last substream from an access unit.
//
// Parameters:
//   - p: the packet.
func (f *coreFilter) change(p *avcodec.Packet) error {
	const startSize = 4
	if len(p.Data) < startSize {
		return audiodec.ErrPacket
	}
	size := int(binary.BigEndian.Uint16(p.Data)&0xFFF) * 2
	if size < startSize || size > len(p.Data) {
		return audiodec.ErrPacket
	}
	position := startSize // The position after the headers.
	hasHeader := len(p.Data) >= 2*startSize && binary.BigEndian.Uint32(p.Data[position:]) == syncWord|typeTrueHD
	if hasHeader {
		h, err := parseHeader(p.Data[position:])
		if err != nil {
			return err
		}
		position += h.size
		f.substreams = h.substreams
	}
	if f.substreams > maxSubstreams {
		return audiodec.ErrPacket
	}
	var headers []byte // The headers of the substreams that stay.
	end := 0           // The end of the last of these substreams.
	for i := range f.substreams {
		length := 2
		if position < len(p.Data) && p.Data[position]&0x80 != 0 {
			length = 4
		}
		if position+length > len(p.Data) {
			return audiodec.ErrPacket
		}
		if i < coreSubstreams {
			headers = append(headers, p.Data[position:][:length]...)
			end = int(binary.BigEndian.Uint16(p.Data[position:])&0xFFF) * 2
		}
		position += length
	}
	if position+end >= size {
		return nil
	}

	output := append([]byte(nil), p.Data[:startSize]...)
	if hasHeader {
		output = append(output, p.Data[startSize:][:headerSize]...)
		h := output[startSize:]
		h[16] = h[16]&0x0c | byte(min(f.substreams, coreSubstreams))<<4
		h[17] &= 0x7f
		h[25] &= 0xfe // There is no extension.
		binary.BigEndian.PutUint16(h[26:], 0)
		binary.BigEndian.PutUint16(h[26:], headerSum(h))
	}
	output = append(output, headers...)
	output = append(output, p.Data[position:][:end]...)
	binary.BigEndian.PutUint16(output, uint16(len(output)/2))
	output[0] |= (parity(output[:startSize], headers) ^ 0xF) << 4
	p.Data = output
	return nil
}
