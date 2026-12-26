// Headers of the codecs from Xiph
// Copyright (C) 2007 The FFmpeg Project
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

// Ported to Go from libavcodec/xiph.c in FFmpeg 9.1.

// Package xiph reads the headers that Vorbis, Theora and similar codecs have in common.
package xiph

import (
	"encoding/binary"
	"fmt"

	"github.com/avsuite-go/ffmpeg/avutil"
)

// errSize is the error if the sizes in the extradata do not agree with its length.
var errSize = fmt.Errorf("the sizes of the headers are not correct: %w", avutil.ErrInvalidData)

// Split finds the three headers in the extradata of a stream. The extradata can have the form of FFmpeg, in which each
// header has 2 bytes for its size, or the form of Matroska.
//
// Parameters:
//   - extradata: the extradata.
//   - first: the size of the first header. The function uses it to recognize the form.
//
// The result uses the memory of the extradata.
func Split(extradata []byte, first int) (headers [3][]byte, err error) {
	switch {
	case len(extradata) >= 6 && int(binary.BigEndian.Uint16(extradata)) == first:
		for i := range headers {
			if len(extradata) < 2 {
				return headers, errSize
			}
			size := int(binary.BigEndian.Uint16(extradata))
			if extradata = extradata[2:]; size > len(extradata) {
				return headers, errSize
			}
			headers[i], extradata = extradata[:size:size], extradata[size:]
		}
		return headers, nil
	case len(extradata) >= 3 && extradata[0] == 2:
		rest := extradata[1:]
		var sizes [2]int
		for i := range sizes {
			size, used := ReadLace(rest)
			if used == 0 {
				return headers, errSize
			}
			sizes[i], rest = size, rest[used:]
		}
		if sizes[0]+sizes[1] > len(rest) {
			return headers, errSize
		}
		headers[0] = rest[:sizes[0]:sizes[0]]
		headers[1] = rest[sizes[0]:][:sizes[1]:sizes[1]]
		headers[2] = rest[sizes[0]+sizes[1]:]
		return headers, nil
	}
	return headers, fmt.Errorf("the extradata does not contain three headers: %w", avutil.ErrInvalidData)
}

// Join puts three headers into extradata that has the form of Matroska.
//
// Parameters:
//   - headers: the headers.
func Join(headers [3][]byte) []byte {
	data := []byte{2}
	data = AppendLace(data, len(headers[0]))
	data = AppendLace(data, len(headers[1]))
	for _, header := range headers {
		data = append(data, header...)
	}
	return data
}

// ReadLace reads a number that is the sum of its bytes. The last byte is less than 255.
//
// Parameters:
//   - data: the bytes.
//
// The result is the number, and the number of bytes. The second result is zero if data ends too early.
func ReadLace(data []byte) (number, used int) {
	for i, b := range data {
		if number += int(b); b < 255 {
			return number, i + 1
		}
	}
	return 0, 0
}

// AppendLace writes a number in the form that ReadLace reads.
//
// Parameters:
//   - dst: the buffer.
//   - number: the number.
func AppendLace(dst []byte, number int) []byte {
	for ; number >= 255; number -= 255 {
		dst = append(dst, 255)
	}
	return append(dst, byte(number))
}
