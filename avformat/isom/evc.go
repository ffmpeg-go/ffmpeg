// Configuration record of EVC
// Copyright (c) 2022 Dawid Kozinski <d.kozinski@samsung.com>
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

// Ported to Go from libavformat/evc.c in FFmpeg 9.1.

package isom

import (
	"encoding/binary"

	"github.com/avsuite-go/ffmpeg/avcodec/evc"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// evcArrays gives the order of the units in a record.
var evcArrays = [...]byte{evc.UnitSPS, evc.UnitPPS, evc.UnitAPS, evc.UnitMessages}

// evcRecord is the contents of a configuration record.
type evcRecord struct {
	profile, level        byte
	tools                 uint64 // The tools that the stream uses.
	chroma                byte
	lumaDepth, colorDepth byte // The bit depth minus 8.
	width, height         uint16
	arrays                [len(evcArrays)]unitArray
}

// AppendEVC adds the configuration record evcC of an EVC stream to a slice.
//
// Parameters:
//   - dst: the function appends the record to this slice.
//   - extradata: a record, or parameter sets with a size of 4 bytes before each one.
//   - complete: true if the stream has no parameter sets in its packets.
func AppendEVC(dst, extradata []byte, complete bool) ([]byte, error) {
	const sizeBytes, lastType = 4, 62
	if len(extradata) < 8 {
		return dst, configurationError("EVC")
	}
	if extradata[0] == 1 {
		return append(dst, extradata...), nil
	}
	var e evcRecord
	for len(extradata) > sizeBytes {
		size := int64(binary.BigEndian.Uint32(extradata))
		if extradata = extradata[sizeBytes:]; size == 0 || size > int64(len(extradata)) {
			break
		}
		unit := extradata[:size]
		extradata = extradata[size:]
		if kind := int(unit[0]>>1&0x3F) - 1; kind < 0 || kind > lastType || !e.add(unit, byte(kind), complete) {
			return dst, configurationError("EVC")
		}
	}
	const longestList = 16
	if count := len(e.arrays[0].units); count == 0 || count > longestList {
		return dst, configurationError("EVC")
	}
	return e.appendTo(dst), nil
}

// add adds a unit to the record. It ignores the types that a record cannot contain. The result is false if the unit is
// not correct.
//
// Parameters:
//   - unit: the unit.
//   - kind: the type of the unit.
//   - complete: refer to [AppendEVC].
func (e *evcRecord) add(unit []byte, kind byte, complete bool) bool {
	for i, candidate := range evcArrays {
		if kind != candidate {
			continue
		}
		a := &e.arrays[i]
		a.kind, a.complete = kind, complete && kind != evc.UnitMessages
		return a.add(unit) == nil && (kind != evc.UnitSPS || e.parseSPS(unit))
	}
	return true
}

// parseSPS reads the format from a sequence parameter set. The result is false if the set is not correct.
//
// Parameters:
//   - unit: the unit.
func (e *evcRecord) parseSPS(unit []byte) bool {
	const deepest = 14 // The largest number of bits in a sample.
	if len(unit) <= unitHeader {
		return false
	}
	r := bitio.NewReader(unit[unitHeader:])
	f, ok := evc.ReadFormat(&r)
	e.profile, e.level, e.tools = byte(f.Profile), byte(f.Level), f.Tools
	e.width, e.height = uint16(f.Width), uint16(f.Height)
	e.chroma, e.lumaDepth, e.colorDepth = byte(f.Chroma), byte(f.LumaDepth-8), byte(f.ColorDepth-8)
	return ok && f.LumaDepth <= deepest && f.ColorDepth <= deepest
}

// appendTo writes the record.
//
// Parameters:
//   - dst: the function appends the record to this slice.
func (e *evcRecord) appendTo(dst []byte) []byte {
	dst = append(dst, 1, e.profile, e.level)
	dst = binary.BigEndian.AppendUint64(dst, e.tools)
	dst = append(dst, e.chroma<<6|e.lumaDepth<<3|e.colorDepth)
	dst = binary.BigEndian.AppendUint16(dst, e.width)
	dst = binary.BigEndian.AppendUint16(dst, e.height)
	dst = append(dst, 3) // The number of bytes in the size of a unit minus one.
	position := len(dst)
	dst = append(dst, 0)
	for i := range e.arrays {
		if a := &e.arrays[i]; len(a.units) > 0 {
			dst = a.appendTo(dst, true)
			dst[position]++
		}
	}
	return dst
}
