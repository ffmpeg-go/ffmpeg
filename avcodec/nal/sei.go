// Supplemental enhancement information of H.264, HEVC and VVC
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

// Ported to Go from libavcodec/h264_sei.c and hevc/sei.c in FFmpeg 9.1.

package nal

import "iter"

// Messages returns the types and the contents of the messages in a unit with supplemental enhancement information (SEI).
// It stops at the first damaged message.
//
// Parameters:
//   - data: the contents of the unit after its header, without the bytes that prevent an incorrect start code.
func Messages(data []byte) iter.Seq2[int, []byte] {
	// number reads a number that is the sum of all bytes up to the first byte that is not 255.
	number := func() (sum int, ok bool) {
		for len(data) > 0 {
			b := data[0]
			data = data[1:]
			if sum += int(b); b != 255 {
				return sum, true
			}
		}
		return 0, false
	}
	return func(yield func(int, []byte) bool) {
		// The last byte contains only the end marker.
		for len(data) > 2 && (data[0] != 0 || data[1] != 0) {
			kind, hasKind := number()
			size, hasSize := number()
			if !hasKind || !hasSize || size > len(data) || !yield(kind, data[:size]) {
				return
			}
			data = data[size:]
		}
	}
}
