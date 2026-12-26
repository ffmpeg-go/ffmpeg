// TAK common code
// Copyright (c) 2012 Paul B Mahol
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

// Ported to Go from libavcodec/tak.c in FFmpeg 9.1.

package tak

import (
	"encoding/binary"
	"slices"

	"github.com/avsuite-go/ffmpeg/internal/audiodec"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

const (
	syncWord      = 0xA0FF
	leastHeader   = 8  // The number of bytes in the shortest header.
	longestHeader = 37 // The number of bytes in the longest header.
	checksumSize  = 3
	leastRate     = 6000
)

// These bits are the flags of a frame.
const (
	flagLast = 1 << iota
	flagInfo
	flagMetadata
)

// Codec is the type of the stream.
type Codec int

// These are the types that have a decoder.
const (
	Stereo       Codec = 2 // One or two channels.
	Multichannel Codec = 4
)

// Info describes a stream. It is in the header of the file and in some of the frames.
type Info struct {
	Codec        Codec
	DataType     int // Zero for integer samples.
	SampleRate   int
	Channels     int
	Depth        int    // The number of bits in a sample.
	Layout       uint64 // The mask of the channels, or zero.
	Samples      int64  // The number of samples for each channel in the file.
	FrameSamples int    // The number of samples for each channel in a frame.
}

// speakers contains the mask for each channel number of TAK.
var speakers = []uint64{
	0, 1 << 0, 1 << 1, 1 << 2, 1 << 3, 1 << 4, 1 << 5, 1 << 6, 1 << 7, 1 << 8, 1 << 9, 1 << 10, 1 << 11, 1 << 12, 1 << 13, 1 << 14,
	1 << 15, 1 << 16, 1 << 17,
}

// ParseInfo reads the description of a stream.
//
// Parameters:
//   - data: the block of the file with the description.
func ParseInfo(data []byte) (Info, error) {
	var info Info
	r := bitio.NewLittleReader(data)
	err := info.read(&r)
	return info, err
}

// read reads the description of a stream.
//
// Parameters:
//   - r: the data.
func (info *Info) read(r *bitio.LittleReader) error {
	info.Codec = Codec(r.Bits(6))
	r.Skip(4) // The profile of the encoder.
	size := int(r.Bits(4))
	info.Samples = int64(r.Bits64(35))
	info.DataType = int(r.Bits(3))
	info.SampleRate = int(r.Bits(18)) + leastRate
	info.Depth = int(r.Bits(5)) + 8
	info.Channels = int(r.Bits(4)) + 1
	info.Layout = 0
	if r.Flag() {
		r.Skip(5) // The number of significant bits.
		if r.Flag() {
			for range info.Channels {
				if speaker := int(r.Bits(6)); speaker < len(speakers) {
					info.Layout |= speakers[speaker]
				}
			}
		}
	}
	samples, most := 0, 1<<14
	switch durations, sizes := []int{3, 4, 6, 8}, []int{4096, 8192, 16384, 512, 1024, 2048}; {
	case size < len(durations):
		samples = info.SampleRate * durations[size] >> 5
	case size < len(durations)+len(sizes):
		samples, most = sizes[size-len(durations)], info.SampleRate>>2
	}
	if samples <= 0 || samples > most {
		return audiodec.ErrHeader
	}
	info.FrameSamples = samples
	return nil
}

// header is the header of a frame.
type header struct {
	Info
	flags       uint32
	lastSamples int // The number of samples for each channel in the last frame of the file, or zero for a different frame.
}

// read reads the header of a frame. The description of the stream changes only if it is in the header.
//
// Parameters:
//   - r: the data.
func (h *header) read(r *bitio.LittleReader) error {
	if r.Bits(16) != syncWord {
		return audiodec.ErrPacket
	}
	h.flags = r.Bits(3)
	r.Skip(21) // The number of the frame.
	h.lastSamples = 0
	if h.flags&flagLast != 0 {
		h.lastSamples = int(r.Bits(14)) + 1
		r.Skip(2)
	}
	if h.flags&flagInfo != 0 {
		if err := h.Info.read(r); err != nil {
			return err
		}
		if r.Bits(6) != 0 {
			r.Skip(25)
		}
		r.Skip(-r.Position() & 7)
	}
	if h.flags&flagMetadata != 0 || r.Left() < 8*checksumSize {
		return audiodec.ErrPacket
	}
	r.Skip(8 * checksumSize)
	return nil
}

// samples returns the number of samples for each channel in the frame.
func (h *header) samples() int {
	if h.lastSamples > 0 {
		return h.lastSamples
	}
	return h.FrameSamples
}

// IsIntact examines the checksum at the end of a frame or of a block with metadata.
//
// Parameters:
//   - block: the block with its checksum.
func IsIntact(block []byte) bool {
	size := len(block) - checksumSize
	if size < 1 {
		return false
	}
	sum := binary.LittleEndian.AppendUint32(nil, checksums.Update(0xB704CE, block[:size]))
	return slices.Equal(sum[:checksumSize], block[size:])
}
