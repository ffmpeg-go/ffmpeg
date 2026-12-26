// Opus parser
// Copyright (c) 2013-2014 Mozilla Corporation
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

// Ported to Go from libavcodec/opus/parser.c and libavcodec/bsf/opus_metadata.c in FFmpeg 9.1.

package opus

import (
	"encoding/binary"
	"fmt"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	avcodec.RegisterParser(&avcodec.ParserDescriptor{
		Name: "opus", Codecs: []avcodec.ID{avcodec.Opus}, New: func() avcodec.FrameParser { return &parser{} },
	})
	avcodec.RegisterBitstreamFilter(&avcodec.BitstreamFilterDescriptor{
		Name: "opus_metadata", Codecs: []avcodec.ID{avcodec.Opus}, Options: []string{"gain"}, New: newMetadataFilter,
	})
}

// newMetadataFilter makes a filter that changes the gain in the header.
//
// Parameters:
//   - format, options: refer to [avcodec.BitstreamFilterDescriptor].
func newMetadataFilter(format *avcodec.BitstreamFormat, options *avutil.Options) (avcodec.BitstreamFilter, error) {
	gain := options.Int("gain", 0, math.MinInt16, math.MaxInt16)
	if len(format.Extradata) < 19 {
		return nil, fmt.Errorf("the Opus stream has no header: %w", avutil.ErrInvalidData)
	}
	header := append([]byte(nil), format.Extradata...)
	binary.LittleEndian.PutUint16(header[16:], uint16(gain))
	format.Extradata = header
	return avcodec.PacketFilter(func(*avcodec.Packet) error { return nil }), nil
}

// The first two bytes of a packet in an MPEG transport stream.
const (
	controlMark = 0x7FE0
	controlMask = 0xFFE0
)

// parser finds the durations of the packets. In an MPEG transport stream, it also finds the packets.
type parser struct {
	avcodec.Combiner
	header     *header
	hasControl bool // Each packet has a header for MPEG transport streams.
}

// Parse implements [avcodec.FrameParser].
func (v *parser) Parse(p *avcodec.Parser, stream *avcodec.Parameters, data []byte) ([]byte, int) {
	stream.SampleRate = SampleRate
	if len(stream.Extradata) > 0 && v.header == nil {
		h, err := parseHeader(stream.Extradata, stream.Layout.Channels)
		if err != nil {
			return nil, len(data)
		}
		v.header, stream.Layout, stream.InitialPadding = h, h.layout, h.delay
	}
	if len(data) == 0 {
		if v.hasControl {
			frame, _ := v.Combine(0, nil)
			return frame, 0
		}
		return nil, 0
	}
	if len(data) > 2 && !p.Complete && binary.BigEndian.Uint16(data)&controlMask == controlMark {
		v.hasControl = true
	}
	if p.Complete || !v.hasControl {
		if !v.measure(p, data) {
			return nil, len(data)
		}
		return data, len(data)
	}

	start, size := v.findPacket(data)
	if start < 0 {
		return nil, len(data)
	}
	next := avcodec.NotFound
	if v.Started {
		if v.Started = false; !v.measure(p, data[start:start+size]) {
			return nil, len(data)
		}
		next = start + size
		v.State = math.MaxUint32
	}
	frame, isComplete := v.Combine(next, data)
	if !isComplete {
		return nil, len(data)
	}
	return frame[start:], next
}

// measure sets the duration of a packet. The result is false if the packet is damaged.
//
// Parameters:
//   - p: the function sets Duration.
//   - packet: the packet.
func (v *parser) measure(p *avcodec.Parser, packet []byte) bool {
	var info packetInfo
	if info.parse(packet, v.header != nil && v.header.streams > 1) != nil {
		return false
	}
	p.Duration = len(info.frames) * info.duration
	return true
}

// findPacket finds the header of a packet in an MPEG transport stream.
//
// Parameters:
//   - data: the bytes.
//
// The results are the position and the size of the packet. The function sets Started if it finds a header. The position is
// negative if the header is damaged.
func (v *parser) findPacket(data []byte) (start, size int) {
	state := v.State
	for i, b := range data[:max(len(data)-2, 0)] {
		if state = state<<8 | uint32(b); state&controlMask == controlMark {
			start, size = controlHeader(data[:len(data)+1-max(i, 1)])
			v.Started = start >= 0
			return start, size
		}
	}
	v.State = state
	return 0, 0
}

// controlHeader reads the header of a packet in an MPEG transport stream.
//
// Parameters:
//   - data: the bytes.
//
// The results are the position and the size of the packet. The position is negative if the header is damaged.
func controlHeader(data []byte) (start, size int) {
	// next returns the next byte, or zero after the end.
	position := 1
	next := func() int {
		position++
		if position > len(data) {
			return 0
		}
		return int(data[position-1])
	}
	flags := next()
	for {
		v := next()
		if size += v; v != 0xFF {
			break
		}
	}
	for _, flag := range [2]int{0x10, 0x08} { // The samples to remove at the start and at the end.
		if flags&flag != 0 {
			position += 2
		}
	}
	if flags&0x04 != 0 {
		position += next()
	}
	if position = min(position, len(data)); position+size > len(data) {
		return -1, 0
	}
	return position, size
}
