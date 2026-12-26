// Configuration record of APV
// Copyright (c) 2025 Dawid Kozinski <d.kozinski@samsung.com>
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

// Ported to Go from libavformat/apv.c and libavcodec/cbs_apv.c in FFmpeg 9.1.

package isom

import (
	"encoding/binary"
	"slices"

	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// APVRecord collects the formats of all frames in an APV stream for the box apvC.
type APVRecord struct{ entries []apvEntry }

// apvEntry contains the formats of the frames of one type.
type apvEntry struct {
	kind   byte
	frames [][]byte // The formats in the form that the box has.
}

// Add adds the formats of the frames in a packet.
//
// Parameters:
//   - packet: the packet.
func (a *APVRecord) Add(packet []byte) error {
	const signature = 0x61507631 // The letters "aPv1".
	if len(packet) < 8 || binary.BigEndian.Uint32(packet) != signature {
		return configurationError("APV")
	}
	for packet = packet[4:]; len(packet) > 0; {
		if len(packet) < 8 {
			return configurationError("APV")
		}
		size := int64(binary.BigEndian.Uint32(packet))
		if packet = packet[4:]; size < 8 || size > int64(len(packet)) {
			return configurationError("APV")
		}
		switch kind := packet[0]; kind {
		case 1, 2, 25, 26, 27: // These types are frames.
			if !a.addFrame(kind, packet[4:size]) {
				return configurationError("APV")
			}
		}
		packet = packet[size:]
	}
	return nil
}

// addFrame adds the format of a frame. The result is false if the header of the frame is not correct.
//
// Parameters:
//   - kind: the type of the frame.
//   - header: the header.
func (a *APVRecord) addFrame(kind byte, header []byte) bool {
	r := bitio.NewReader(header)
	profile, level, band := byte(r.Bits(8)), byte(r.Bits(8)), byte(r.Bits(3))
	r.Skip(5)
	width, height := r.Bits(24), r.Bits(24)
	chroma, depth, distance := byte(r.Bits(4)), byte(r.Bits(4)), byte(r.Bits(8))
	r.Skip(16)
	hasColor := byte(r.Bit())
	const only420, mostChroma, lowestDepth, highestDepth = 1, 4, 2, 8
	if width == 0 || height == 0 || chroma == only420 || chroma > mostChroma || depth < lowestDepth || depth > highestDepth {
		return false
	}
	if depth%2 != 0 {
		return true // The record cannot contain this format.
	}
	info := []byte{hasColor<<1 | 1, profile, level, band} // The bit tells to ignore the times in the frames.
	info = binary.BigEndian.AppendUint32(info, width)
	info = binary.BigEndian.AppendUint32(info, height)
	info = append(info, chroma<<4|depth, distance)
	if hasColor != 0 {
		info = append(info, byte(r.Bits(8)), byte(r.Bits(8)), byte(r.Bits(8)), byte(r.Bit()<<7))
	}
	if r.Left() < 0 {
		return false
	}
	i := slices.IndexFunc(a.entries, func(e apvEntry) bool { return e.kind == kind })
	if i < 0 {
		i = len(a.entries)
		a.entries = append(a.entries, apvEntry{kind: kind})
	}
	e := &a.entries[i]
	if !slices.ContainsFunc(e.frames, func(frame []byte) bool { return slices.Equal(frame, info) }) {
		if e.frames = append(e.frames, info); len(e.frames) > 255 {
			return false
		}
	}
	return true
}

// AppendTo writes the record.
//
// Parameters:
//   - dst: the function appends the record to this slice.
func (a *APVRecord) AppendTo(dst []byte) []byte {
	dst = append(dst, 1, byte(len(a.entries)))
	for _, e := range a.entries {
		dst = append(dst, e.kind, byte(len(e.frames)))
		for _, frame := range e.frames {
			dst = append(dst, frame...)
		}
	}
	return dst
}
