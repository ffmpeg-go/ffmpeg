// Units of AV1 streams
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

// Ported to Go from libavcodec/av1_parse.h and libavformat/av1.c in FFmpeg 9.1.

// Package av1 reads the units of AV1 streams. The unit of AV1 is the open bitstream unit (OBU).
package av1

import (
	"fmt"
	"iter"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// UnitType is the type of a unit.
type UnitType uint8

// These are the values of [UnitType].
const (
	SequenceHeader       UnitType = 1
	TemporalDelimiter    UnitType = 2
	FrameHeader          UnitType = 3
	TileGroup            UnitType = 4
	Metadata             UnitType = 5
	Frame                UnitType = 6
	RedundantFrameHeader UnitType = 7
	TileList             UnitType = 8
	Padding              UnitType = 15
)

// maxHeaderSize is the largest number of bytes in the header of a unit.
const maxHeaderSize = 2 + 8

// Unit is a part of a stream.
type Unit struct {
	Type              UnitType
	Temporal, Spatial int    // The layers.
	Data              []byte // The full unit.
	Payload           []byte // The unit without its header.
}

// ReadUnit reads the first unit of a stream.
//
// Parameters:
//   - data: the stream.
func ReadUnit(data []byte) (u Unit, err error) {
	r := bitio.NewReader(data[:min(len(data), maxHeaderSize)])
	forbidden := r.Flag()
	u.Type = UnitType(r.Bits(4))
	extended, sized := r.Flag(), r.Flag()
	r.Skip(1)
	if extended {
		u.Temporal, u.Spatial = int(r.Bits(3)), int(r.Bits(2))
		r.Skip(3)
	}
	size := int64(len(data) - r.Position()/8)
	if sized {
		size = r.LEB128()
	}
	start := r.Position() / 8
	if forbidden || r.Left() < 0 || size > int64(len(data)-start) {
		return u, fmt.Errorf("an AV1 unit is not correct: %w", avutil.ErrInvalidData)
	}
	end := start + int(size)
	u.Data, u.Payload = data[:end], data[start:end]
	return u, nil
}

// Units returns the units of a stream. The loop ends after the first error.
//
// Parameters:
//   - data: the stream.
func Units(data []byte) iter.Seq2[Unit, error] {
	return func(yield func(Unit, error) bool) {
		for len(data) > 0 {
			u, err := ReadUnit(data)
			if !yield(u, err) || err != nil {
				return
			}
			data = data[len(u.Data):]
		}
	}
}

// bitLength returns the number of bits in a payload without the bits at its end that have no meaning: a one and all
// zeros after it.
//
// Parameters:
//   - payload: the payload.
func bitLength(payload []byte) int {
	for i := len(payload) - 1; i >= 0; i-- {
		if payload[i] != 0 {
			return i*8 + 7 - bits.TrailingZeros8(payload[i])
		}
	}
	return 0
}

// AppendStored writes the units that a file must have at the end of a buffer. A file does not have the temporal
// delimiters, the repeated headers, the lists of tiles and the padding.
//
// Parameters:
//   - dst: the buffer.
//   - data: the packet.
func AppendStored(dst, data []byte) ([]byte, error) {
	for u, err := range Units(data) {
		if err != nil {
			return dst, err
		}
		switch u.Type {
		case TemporalDelimiter, RedundantFrameHeader, TileList, Padding:
		default:
			dst = append(dst, u.Data...)
		}
	}
	return dst, nil
}
