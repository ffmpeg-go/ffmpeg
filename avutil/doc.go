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

// Package avutil contains the types that all parts of the port share: frames, buffers, sample and pixel
// formats, channel layouts, rational numbers and metadata.
package avutil

import (
	"errors"
	"unsafe"
)

// Errors that callers can examine with [errors.Is].
var (
	// ErrInvalidData shows that the input does not obey its format. It is AVERROR_INVALIDDATA in FFmpeg.
	ErrInvalidData = errors.New("invalid data found when processing input")

	// ErrUnsupported shows that the port does not have the necessary function yet.
	ErrUnsupported = errors.New("not supported yet")
)

// Version is the FFmpeg release that this port follows.
const Version = "9.1"

// View gives access to the samples in a byte buffer. The result uses the same memory.
//
// Samples in frames always have the byte order of the machine. The address of b must be a multiple of the
// size of T. This is always true for the start of a [Buffer] and for each plane of an audio frame.
//
// Parameters:
//   - b: the bytes. View ignores an incomplete sample at the end.
func View[T int8 | uint8 | int16 | uint16 | int32 | uint32 | int64 | uint64 | float32 | float64](b []byte) []T {
	size := int(unsafe.Sizeof(*new(T)))
	if len(b) < size {
		return nil
	}
	return unsafe.Slice((*T)(unsafe.Pointer(unsafe.SliceData(b))), len(b)/size)
}

// Bytes gives access to the memory of a slice of samples. It is the inverse of [View].
//
// Parameters:
//   - samples: the samples.
func Bytes[T int8 | uint8 | int16 | uint16 | int32 | uint32 | int64 | uint64 | float32 | float64](samples []T) []byte {
	return unsafe.Slice((*byte)(unsafe.Pointer(unsafe.SliceData(samples))), len(samples)*int(unsafe.Sizeof(*new(T))))
}
