// Types of NAL units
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

// Ported to Go from libavcodec/h2645_parse.c, h264.h, hevc/hevc.h, vvc.h and lcevc.h in FFmpeg 9.1.

package nal

import (
	"bytes"
	"iter"
)

// Family is a group of codecs with the same header of the NAL units.
type Family uint8

// These are the values of [Family].
const (
	H264 Family = iota
	HEVC
	VVC
	LCEVC
)

// These are the types of NAL units that are important outside a decoder.
const (
	H264Slice, H264KeySlice                = 1, 5
	H264Messages, H264SPS, H264PPS         = 6, 7, 8
	H264Delimiter, H264SPSExtension        = 9, 13
	H264SubsetSPS                          = 15
	HEVCKeyFirst, HEVCKeyLast              = 16, 23
	HEVCSliceLast                          = 31 // The last type for a part of a picture.
	HEVCVPS, HEVCSPS, HEVCPPS              = 32, 33, 34
	HEVCDelimiter                          = 35
	HEVCPrefixMessages, HEVCSuffixMessages = 39, 40
	VVCKeyFirst, VVCKeyLast                = 7, 11
	VVCOperatingPoint, VVCDecoding         = 12, 13
	VVCVPS, VVCSPS, VVCPPS                 = 14, 15, 16
	VVCSuffixAPS                           = 18
	VVCDelimiter                           = 20
	VVCPrefixMessages, VVCSuffixMessages   = 23, 24
	LCEVCSlice, LCEVCKeySlice              = 28, 29
)

// Type returns the type of a unit. The result ok is false if the header is not correct. Then ignore the unit.
//
// Parameters:
//   - unit: the unit.
func (f Family) Type(unit []byte) (kind byte, ok bool) {
	if f == H264 {
		if len(unit) < 1 {
			return 0, false
		}
		return unit[0] & 0x1F, unit[0]&0x80 == 0
	}
	if len(unit) < 2 {
		return 0, false
	}
	temporal := unit[1] & 7 // The number of the temporal layer plus one.
	switch ok = unit[0]&0x80 == 0; f {
	case HEVC:
		const reservedLayer = 63
		return unit[0] >> 1 & 0x3F, ok && temporal > 0 && unit[0]&1<<5|unit[1]>>3 != reservedLayer
	case VVC:
		kind = unit[1] >> 3
		isKey := kind >= VVCKeyFirst && kind <= VVCKeyLast
		return kind, ok && temporal > 0 && (temporal == 1 || !isKey)
	}
	return unit[0] >> 1 & 0x1F, ok && unit[0]&0x40 != 0
}

// IsParameterSet tells if a unit contains parameters for a sequence or a picture.
//
// Parameters:
//   - kind: the type of the unit.
func (f Family) IsParameterSet(kind byte) bool {
	switch f {
	case H264:
		return kind == H264SPS || kind == H264PPS
	case HEVC:
		return kind >= HEVCVPS && kind <= HEVCPPS
	case VVC:
		return kind >= VVCVPS && kind <= VVCPPS
	}
	return false
}

// AppendStartCode writes the start code before a unit at the end of a buffer.
//
// Parameters:
//   - dst: the buffer.
//   - kind: the type of the unit.
//   - isFirst: true if the unit is the first one of a packet.
func (f Family) AppendStartCode(dst []byte, kind byte, isFirst bool) []byte {
	// The standards require a longer start code for these units.
	if isFirst || f.IsParameterSet(kind) || f == VVC && kind >= VVCOperatingPoint && kind <= VVCSuffixAPS {
		dst = append(dst, 0)
	}
	return append(dst, startCode...)
}

// AppendUnit writes a start code and a unit at the end of a buffer.
//
// Parameters:
//   - dst: the buffer.
//   - unit: the unit.
//   - isFirst: true if the unit is the first one of a packet.
func (f Family) AppendUnit(dst, unit []byte, isFirst bool) []byte {
	kind, _ := f.Type(unit)
	return append(f.AppendStartCode(dst, kind, isFirst), unit...)
}

// AppendLong writes a unit with a start code of 4 bytes at the end of a buffer.
//
// Parameters:
//   - dst: the buffer.
//   - unit: the unit.
func AppendLong(dst, unit []byte) []byte {
	return append(append(dst, 0, 0, 0, 1), unit...)
}

// StartCodes returns the position of each start code in a stream and the byte after the code. Codecs that do not have NAL
// units, such as MPEG-2, use the same start codes.
//
// Parameters:
//   - data: the stream.
func StartCodes(data []byte) iter.Seq2[int, byte] {
	return func(yield func(int, byte) bool) {
		for position := 0; ; position++ {
			next := bytes.Index(data[position:], startCode)
			if next < 0 {
				return
			}
			position += next
			if position+3 >= len(data) || !yield(position, data[position+3]) {
				return
			}
		}
	}
}

// RawLength returns the number of bytes in a unit that contain the given number of bytes of its contents. The difference is
// the bytes that prevent an incorrect start code.
//
// Parameters:
//   - raw: a part of the unit.
//   - size: the number of bytes of the contents.
func RawLength(raw []byte, size int) int {
	zeros, i := 0, 0
	for ; i < len(raw); i++ {
		if zeros >= 2 && raw[i] == 3 {
			zeros = 0
			continue
		}
		if size == 0 {
			break
		}
		size--
		if zeros++; raw[i] != 0 {
			zeros = 0
		}
	}
	return i
}
