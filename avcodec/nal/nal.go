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
		start := bytes.Index(data, startCode)
		for start >= 0 {
			if data = data[start+len(startCode):]; len(data) == 0 {
				return
			}
			unit := data
			if start = bytes.Index(data, startCode); start >= 0 {
				unit = data[:start]
			}
			if !yield(bytes.TrimRight(unit, "\x00")) {
				return
			}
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

// Payload returns the contents of a NAL unit without the bytes that prevent an incorrect start code.
//
// Parameters:
//   - unit: the NAL unit.
//   - header: the number of bytes in its header. The function copies the header as it is.
func Payload(unit []byte, header int) []byte {
	header = min(header, len(unit))
	payload := append(make([]byte, 0, len(unit)), unit[:header]...)
	rest := unit[header:]
	for {
		i := bytes.Index(rest, []byte{0, 0, 3})
		if i < 0 {
			return append(payload, rest...)
		}
		payload = append(payload, rest[:i+2]...)
		rest = rest[i+3:]
	}
}
