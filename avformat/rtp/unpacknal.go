// RTP input of H.264 and HEVC
// Copyright (c) 2006 Ryan Martell <rdm4@martellventures.com>
// Copyright (c) 2014 Thomas Volkert <thomas@homer-conferencing.com>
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

// Ported to Go from libavformat/rtpdec_h264.c and libavformat/rtpdec_hevc.c in FFmpeg 9.1.

package rtp

import (
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/avsuite-go/ffmpeg/avutil"
)

// unitStart is the marker before each NAL unit.
var unitStart = []byte{0, 0, 0, 1}

// parameterSets adds the NAL units in a list to a buffer, with a marker before each unit.
//
// Parameters:
//   - dst: the buffer.
//   - list: the units in the form base64, with commas between them.
func parameterSets(dst []byte, list string) []byte {
	for text := range strings.SplitSeq(list, ",") {
		if unit, err := decodeBase64(text); err == nil && len(unit) > 0 {
			dst = append(append(dst, unitStart...), unit...)
		}
	}
	return dst
}

// emitGroup makes a packet from a group of NAL units. Before each unit is its size.
//
// Parameters:
//   - data: the group.
//   - between: the number of bytes after each unit that do not belong to it.
func (r *Receiver) emitGroup(data []byte, between int) error {
	var parts [][]byte
	for len(data) > 2 {
		size := int(binary.BigEndian.Uint16(data))
		if data = data[2:]; size > len(data) {
			return errSize
		}
		parts = append(parts, unitStart, data[:size])
		data = data[min(size+between, len(data)):]
	}
	r.emit(parts...)
	return nil
}

// avcUnpacker receives H.264. Refer to RFC 6184.
type avcUnpacker struct{ *Receiver }

// newAVCUnpacker makes an [avcUnpacker].
//
// Parameters:
//   - r: the receiver.
func newAVCUnpacker(r *Receiver) (unpacker, error) { return &avcUnpacker{r}, nil }

// parameter implements [configurable].
func (u *avcUnpacker) parameter(name, value string) error {
	switch name {
	case "packetization-mode":
		if number(value) > 1 {
			u.warn("RTP: the program does not support the interleaved mode of H.264")
		}
	case "sprop-parameter-sets":
		if value == "" || strings.HasSuffix(value, ",") {
			u.warn("RTP: the description of the H.264 stream has no picture parameter set")
			return nil
		}
		u.Stream.Extradata = parameterSets(nil, value)
	}
	return nil
}

// configure implements [configurable].
func (*avcUnpacker) configure() error { return nil }

// unpack implements [unpacker].
func (u *avcUnpacker) unpack(a *arrival) error {
	const group, part = 24, 28
	data := a.data
	if len(data) == 0 {
		return errShort
	}
	switch kind := data[0] & 0x1F; {
	case kind < group:
		u.emit(unitStart, data)
	case kind == group:
		return u.emitGroup(data[1:], 0)
	case kind == part:
		const isFirst = 0x80
		if len(data) < 3 {
			return errShort
		}
		if data[1]&isFirst == 0 {
			u.emit(data[2:])
			break
		}
		u.emit(unitStart, []byte{data[0]&0xE0 | data[1]&0x1F}, data[2:])
	default:
		return fmt.Errorf("H.264 NAL units of type %d: %w", kind, avutil.ErrUnsupported)
	}
	return nil
}

// hevcUnpacker receives HEVC. Refer to RFC 7798.
type hevcUnpacker struct {
	*Receiver
	hasOrder bool      // The packets contain the order for the decoder.
	sets     [4][]byte // The parameter sets of each type.
}

// newHEVCUnpacker makes an [hevcUnpacker].
//
// Parameters:
//   - r: the receiver.
func newHEVCUnpacker(r *Receiver) (unpacker, error) { return &hevcUnpacker{Receiver: r}, nil }

// parameter implements [configurable].
func (u *hevcUnpacker) parameter(name, value string) error {
	if name == "sprop-max-don-diff" || name == "sprop-depack-buf-nalus" {
		u.hasOrder = u.hasOrder || number(value) > 0
	}
	if i := slices.Index([]string{"sprop-vps", "sprop-sps", "sprop-pps", "sprop-sei"}, name); i >= 0 {
		u.sets[i] = parameterSets(u.sets[i], value)
	}
	return nil
}

// configure implements [configurable].
func (u *hevcUnpacker) configure() error {
	if all := slices.Concat(u.sets[:]...); len(all) > 0 {
		u.Stream.Extradata = all
	}
	return nil
}

// unpack implements [unpacker].
func (u *hevcUnpacker) unpack(a *arrival) error {
	const headerSize, group, part, last = 2, 48, 49, 50
	data := a.data
	if len(data) <= headerSize {
		return errShort
	}
	kind := data[0] >> 1 & 0x3F
	switch {
	case data[0]&1 != 0 || data[1]&0xF8 != 0:
		return fmt.Errorf("HEVC with several layers: %w", avutil.ErrUnsupported)
	case data[1]&7 == 0:
		return errors.New("the time layer of an HEVC packet is not correct")
	case kind >= last:
		return fmt.Errorf("HEVC NAL units of type %d: %w", kind, avutil.ErrUnsupported)
	}
	skip, between := headerSize, 0
	if kind == part {
		skip++ // The header of the part.
	}
	if u.hasOrder {
		skip, between = skip+2, 1
	}
	if kind < group {
		u.emit(unitStart, data)
		return nil
	}
	if len(data) < skip {
		return errShort
	}
	body := data[skip:]
	if kind == group {
		return u.emitGroup(body, between)
	}
	const isFirst, isLast = 0x80, 0x40
	flags := data[headerSize]
	switch {
	case len(body) == 0:
	case flags&isFirst == 0:
		u.emit(body)
	case flags&isLast != 0:
		return errors.New("the flags of a part of an HEVC unit are not correct")
	default:
		u.emit(unitStart, []byte{data[0]&0x81 | flags&0x3F<<1, data[1]}, body)
	}
	return nil
}
