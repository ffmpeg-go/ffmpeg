// Durations of Vorbis packets
// Copyright (c) 2012 Justin Ruggles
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

// Ported to Go from libavcodec/vorbis_parser.c in FFmpeg 9.1.

// Package vorbis reads the headers of Vorbis streams and calculates the durations of the packets.
package vorbis

import (
	"fmt"
	"math/bits"
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/xiph"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

func init() {
	avcodec.RegisterParser(&avcodec.ParserDescriptor{
		Name: "vorbis", Codecs: []avcodec.ID{avcodec.Vorbis}, New: func() avcodec.FrameParser { return &parser{} },
	})
}

// HeaderSize is the size of the first header of a stream.
const HeaderSize = 30

// PacketKind is the type of a packet.
type PacketKind int

// These are the values of [PacketKind].
const (
	Audio PacketKind = iota
	Identification
	Comment
	Setup
	Unknown // A header that the standard does not have.
)

// kindOf returns the type of a packet from its first byte.
//
// Parameters:
//   - first: the byte.
func kindOf(first byte) PacketKind {
	switch {
	case first&1 == 0:
		return Audio
	case first <= 5:
		return PacketKind(first/2) + Identification
	}
	return Unknown
}

// checkHeader checks the start of a header.
//
// Parameters:
//   - header: the header.
//   - kind: the type that it must have.
//   - size: the smallest correct size.
func checkHeader(header []byte, kind PacketKind, size int) error {
	if len(header) < size || kindOf(header[0]) != kind || string(header[1:7]) != "vorbis" {
		return fmt.Errorf("a Vorbis header is not correct: %w", avutil.ErrInvalidData)
	}
	return nil
}

// Timing calculates the durations of the packets. A packet contains one block, and its duration also depends on the block
// before it.
type Timing struct {
	blocks   [2]int // The number of samples in a short block and in a long block.
	long     []bool // This tells for each mode if it uses long blocks.
	modeMask byte   // The bits of the mode in the first byte of a packet.
	prevMask byte   // The bit for the size of the block before this one.
	previous int    // The number of samples in the block before this one.
}

// NewTiming reads the headers.
//
// Parameters:
//   - extradata: the extradata of the stream.
func NewTiming(extradata []byte) (*Timing, error) {
	headers, err := xiph.Split(extradata, HeaderSize)
	if err != nil {
		return nil, err
	}
	t := &Timing{}
	first := headers[0]
	if err := checkHeader(first, Identification, HeaderSize); err != nil {
		return nil, err
	}
	if first[29]&1 == 0 {
		return nil, fmt.Errorf("the last bit of the Vorbis header is not set: %w", avutil.ErrInvalidData)
	}
	t.blocks = [2]int{1 << (first[28] & 15), 1 << (first[28] >> 4)}
	if err := t.readModes(headers[2]); err != nil {
		return nil, err
	}
	t.previous = t.block(t.long[0])
	return t, nil
}

// block returns the number of samples in a block.
//
// Parameters:
//   - long: true for a long block.
func (t *Timing) block(long bool) int {
	if long {
		return t.blocks[1]
	}
	return t.blocks[0]
}

// readModes finds the modes at the end of the setup header. The fields before them have different sizes. Thus the function
// reads the header from its end, and it looks for the number of modes.
//
// Parameters:
//   - header: the header.
func (t *Timing) readModes(header []byte) error {
	if err := checkHeader(header, Setup, 7); err != nil {
		return err
	}
	const modeSize = 41 // The number of bits for each mode.
	incorrect := fmt.Errorf("the modes of the Vorbis stream are not correct: %w", avutil.ErrInvalidData)

	reversed := slices.Clone(header)
	slices.Reverse(reversed)
	r := bitio.NewReader(reversed)
	for !r.Flag() { // The last bit of the header is set. Only zeros follow it.
		if r.Left() <= 97 {
			return incorrect
		}
	}
	start, count := r.Position(), 0
	for modes := 1; modes <= 64 && r.Left() >= 97; modes++ {
		// The number of the mapping is small, and the types of the window and of the transform are zero.
		if r.Bits(8) > 63 || r.Bits(16) != 0 || r.Bits(16) != 0 {
			break
		}
		r.Skip(1)
		if next := r; int(next.Bits(6))+1 == modes {
			count = modes
		}
	}
	// With a maximum of 63 modes, the size of the block before this one is always in the first byte of a packet.
	if count == 0 || count > 63 {
		return incorrect
	}
	t.modeMask = byte((1<<max(bits.Len(uint(count-1)), 1) - 1) << 1)
	t.prevMask = (t.modeMask | 1) + 1
	t.long = make([]bool, count)
	r.SetPosition(start)
	for i := count - 1; i >= 0; i-- {
		r.Skip(modeSize - 1)
		t.long[i] = r.Flag()
	}
	return nil
}

// Duration returns the number of samples in a packet, and the type of the packet. A header has no samples.
//
// Parameters:
//   - packet: the packet.
//
// The error shows that the packet is damaged.
func (t *Timing) Duration(packet []byte) (samples int, kind PacketKind, err error) {
	if len(packet) == 0 {
		return 0, Audio, nil
	}
	first := packet[0]
	if kind = kindOf(first); kind != Audio {
		return 0, kind, nil
	}
	mode := 0
	if len(t.long) > 1 {
		mode = int(first&t.modeMask) >> 1
	}
	if mode >= len(t.long) {
		return 0, Audio, fmt.Errorf("the mode of a Vorbis packet is not correct: %w", avutil.ErrInvalidData)
	}
	previous, current := t.previous, t.block(t.long[mode])
	if t.long[mode] {
		previous = t.block(first&t.prevMask != 0)
	}
	t.previous = current
	return (previous + current) >> 2, Audio, nil
}

// Reset prepares for a packet that does not follow the last packet.
func (t *Timing) Reset() { t.previous = t.blocks[0] }

// parser finds the durations of the packets.
type parser struct {
	timing *Timing
	tried  bool // The parser already examined the extradata.
}

// Parse implements [avcodec.FrameParser].
func (v *parser) Parse(p *avcodec.Parser, stream *avcodec.Parameters, data []byte) ([]byte, int) {
	if !v.tried && len(stream.Extradata) > 0 {
		v.timing, _ = NewTiming(stream.Extradata)
		v.tried = true
	}
	if v.timing != nil {
		if samples, kind, err := v.timing.Duration(data); err == nil && kind == Audio {
			p.Duration = samples
		}
	}
	return data, len(data)
}
