// RTP input of AV1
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

// Ported to Go from libavformat/rtpdec_av1.c in FFmpeg 9.1.

package rtp

import (
	"encoding/binary"
	"errors"
	"fmt"

	"github.com/avsuite-go/ffmpeg/avutil"
)

// These are the types of AV1 units that a sender must remove.
const (
	av1TemporalDelimiter = 2
	av1TileList          = 8
)

// av1Unpacker receives AV1. It puts the size back into the header of each unit, and a delimiter before each frame.
//
// If a packet is missing, the unpacker waits for the next key frame, because the frames after the missing one need it.
type av1Unpacker struct {
	*Receiver
	frame    []byte // The complete units of the frame.
	unit     []byte // The unit that continues in the next packet. It is empty if there is no such unit.
	time     uint32
	starts   bool // The next unit is the first one of a frame.
	isKey    bool
	waitsKey bool
	broken   bool   // Ignore the rest of the frame. FFmpeg makes such frames in some conditions, but the frames after them are good.
	next     uint16 // The number of the next packet.
}

// newAV1Unpacker makes an [av1Unpacker].
//
// Parameters:
//   - r: the receiver.
func newAV1Unpacker(r *Receiver) (unpacker, error) {
	return &av1Unpacker{Receiver: r, starts: true, waitsKey: true}, nil
}

// needsKeyFrame implements [keyFrameUser].
func (v *av1Unpacker) needsKeyFrame() bool { return v.waitsKey }

// drop removes the frame, and waits for the next key frame.
func (v *av1Unpacker) drop() {
	v.frame, v.unit, v.isKey, v.starts, v.waitsKey = v.frame[:0], v.unit[:0], false, true, true
}

// unpack implements [unpacker].
func (v *av1Unpacker) unpack(a *arrival) error {
	isNext := a.number == v.next
	if v.next = a.number + 1; len(a.data) < 2 {
		return errShort
	}
	flags, data := a.data[0], a.data[1:]
	continues, startsSequence := flags&av1Continues != 0, flags&av1Starts != 0
	switch {
	case continues && startsSequence:
		return errors.New("the first byte of an AV1 packet is not correct")
	case startsSequence:
		if len(v.frame)+len(v.unit) > 0 {
			v.drop() // The end of the frame before did not arrive.
		}
		v.waitsKey, v.isKey = false, true
	case v.waitsKey:
		return nil
	case !isNext:
		v.drop()
		return errors.New("a packet of an AV1 stream is missing; the program waits for the next key frame")
	case continues != (len(v.unit) > 0):
		v.drop()
		return errNoStart
	case !v.starts && a.time != v.time:
		v.drop()
		return errTimes
	}
	if v.broken && a.time == v.time {
		return nil
	}
	v.broken, v.time = false, a.time
	count := int(flags >> av1Count & av1MostCount)
	for i := 1; len(data) > 0; i++ {
		size := len(data)
		if count == 0 || i < count {
			n, used := binary.Uvarint(data)
			if data = data[max(used, 0):]; used <= 0 || n == 0 || n > uint64(len(data)) {
				v.drop()
				return errSize
			}
			size = int(n)
		}
		v.unit = append(v.unit, data[:size]...)
		if data = data[size:]; len(data) == 0 && flags&av1Continued != 0 {
			return nil
		}
		if err := v.endUnit(); err != nil {
			v.drop()
			v.waitsKey, v.broken = false, true
			return err
		}
	}
	if a.marker {
		if len(v.frame) > 0 {
			v.emit(v.frame).Key = v.isKey
		}
		v.frame, v.isKey, v.starts = v.frame[:0], false, true
	}
	return nil
}

// endUnit moves the complete unit to the frame.
func (v *av1Unpacker) endUnit() error {
	const forbidden = 0x80
	unit := v.unit
	v.unit = v.unit[:0]
	if unit[0]&forbidden != 0 {
		return fmt.Errorf("the header of an AV1 unit: %w", avutil.ErrInvalidData)
	}
	if kind := unit[0] >> 3 & 15; kind == av1TemporalDelimiter || kind == av1TileList {
		return nil
	}
	if v.starts {
		v.frame = append(v.frame, av1TemporalDelimiter<<3|av1HasSize, 0)
		v.starts = false
	}
	if unit[0]&av1HasSize != 0 {
		v.frame = append(v.frame, unit...)
		return nil
	}
	header := 1
	if unit[0]&av1HasLayers != 0 {
		header = 2
	}
	if len(unit) < header {
		return errShort
	}
	v.frame = append(append(v.frame, unit[0]|av1HasSize), unit[1:header]...)
	v.frame = binary.AppendUvarint(v.frame, uint64(len(unit)-header))
	v.frame = append(v.frame, unit[header:]...)
	return nil
}
