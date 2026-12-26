// NAL units of H.264, HEVC and VVC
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

// Ported to Go from libavformat/nal.c in FFmpeg 9.1.

// Package nal reads and changes streams of NAL units, which are the packets of H.264, HEVC and VVC.
package nal

import (
	"bytes"
	"encoding/binary"
	"iter"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// startCode is the shortest marker before a NAL unit.
var startCode = []byte{0, 0, 1}

// HasStartCode tells if data starts with a start code. Then it is a stream of the form in Annex B of the standards.
//
// Parameters:
//   - data: the stream or the extradata.
func HasStartCode(data []byte) bool {
	return bytes.HasPrefix(data, startCode) || bytes.HasPrefix(data, []byte{0, 0, 0, 1})
}

// Units returns the NAL units of a stream with start codes. The units do not include the start codes and the zeros at
// their ends.
//
// Parameters:
//   - data: the stream.
func Units(data []byte) iter.Seq[[]byte] {
	return func(yield func([]byte) bool) {
		for unit := range RawUnits(data) {
			if !yield(bytes.TrimRight(unit, "\x00")) {
				return
			}
		}
	}
}

// RawUnits returns the NAL units of a stream with start codes. A unit includes the zeros at its end, also the first zero of
// a start code of 4 bytes.
//
// Parameters:
//   - data: the stream.
func RawUnits(data []byte) iter.Seq[[]byte] {
	return func(yield func([]byte) bool) {
		start := bytes.Index(data, startCode)
		for start >= 0 {
			if data = data[start+len(startCode):]; len(data) == 0 {
				return
			}
			unit := data
			if start = bytes.Index(data, startCode); start >= 0 {
				unit = data[:start]
			}
			if !yield(unit) {
				return
			}
		}
	}
}

// SizedUnits returns the NAL units of a packet that has the size of each unit before it, as in MP4 files. It stops at the
// first unit with an incorrect size.
//
// Parameters:
//   - data: the packet.
//   - sizeBytes: the number of bytes in the size.
func SizedUnits(data []byte, sizeBytes int) iter.Seq[[]byte] {
	return func(yield func([]byte) bool) {
		for len(data) >= sizeBytes && sizeBytes > 0 {
			size := 0
			for _, b := range data[:sizeBytes] {
				size = size<<8 | int(b)
			}
			if data = data[sizeBytes:]; size <= 0 || size > len(data) || !yield(data[:size]) {
				return
			}
			data = data[size:]
		}
	}
}

// AppendWithSizes changes a stream with start codes to the form with a size of 4 bytes before each NAL unit.
//
// Parameters:
//   - dst: the function writes the result at the end of this buffer.
//   - data: the stream.
func AppendWithSizes(dst, data []byte) []byte {
	for unit := range Units(data) {
		dst = binary.BigEndian.AppendUint32(dst, uint32(len(unit)))
		dst = append(dst, unit...)
	}
	return dst
}

// BitLength returns the number of bits in the contents of a NAL unit without its end marker.
//
// Parameters:
//   - payload: the contents.
func BitLength(payload []byte) int {
	payload = bytes.TrimRight(payload, "\x00")
	if len(payload) == 0 {
		return 0
	}
	return len(payload)*8 - bits.TrailingZeros8(payload[len(payload)-1]) - 1
}

// Payload returns the contents of a NAL unit without the bytes that prevent an incorrect start code.
//
// Parameters:
//   - unit: the NAL unit.
//   - header: the number of bytes in its header. The function copies the header as it is.
func Payload(unit []byte, header int) []byte {
	header = min(header, len(unit))
	escape := []byte{0, 0, 3}
	payload := append(make([]byte, 0, len(unit)), unit[:header]...)
	rest := unit[header:]
	for {
		i := bytes.Index(rest, escape)
		if i < 0 {
			return append(payload, rest...)
		}
		payload = append(payload, rest[:i+2]...)
		rest = rest[i+3:]
	}
}

// AppendPayload writes the contents of a NAL unit at the end of a buffer. It adds the bytes that prevent an incorrect start
// code.
//
// Parameters:
//   - dst: the buffer.
//   - payload: the contents.
func AppendPayload(dst, payload []byte) []byte {
	zeros := []byte{0, 0}
	start := 0 // The first byte that is not in the buffer yet.
	for i := 0; ; {
		next := bytes.Index(payload[i:], zeros)
		if next < 0 || i+next+2 >= len(payload) {
			return append(dst, payload[start:]...)
		}
		if i += next + 2; payload[i] <= 3 {
			dst = append(append(dst, payload[start:i]...), 3)
			start = i
		}
	}
}

// SkipCodes skips Exp-Golomb codes. Signed codes and unsigned codes have the same size.
//
// Parameters:
//   - r: the data.
//   - count: the number of codes.
func SkipCodes(r *bitio.Reader, count int) {
	for range count {
		r.UE()
	}
}
