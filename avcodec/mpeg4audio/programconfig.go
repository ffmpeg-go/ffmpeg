// Copy of a program configuration of MPEG-4 audio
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

// Ported to Go from libavcodec/mpeg4audio_copy_pce.h in FFmpeg 9.1.

package mpeg4audio

import "github.com/avsuite-go/ffmpeg/internal/bitio"

// CopyProgramConfig copies a program configuration, which describes a layout of the channels that has no number. The
// function aligns the reader and the writer, because the configuration contains a comment with complete bytes.
//
// Parameters:
//   - w: gets the configuration.
//   - r: has the configuration. The number of the element is not a part of it.
func CopyProgramConfig(w *bitio.Writer, r *bitio.Reader) {
	field := func(n int) int {
		v := r.Bits(n)
		w.Bits(n, v)
		return int(v)
	}
	field(10)                                // The tag, the object type and the number of the sample rate.
	large := field(4) + field(4) + field(4)  // The elements at the front, at the sides and at the back.
	small := field(2) + field(3)             // The low frequency elements and the data elements.
	large += field(4)                        // The coupling elements.
	for _, size := range [...]int{4, 4, 3} { // The mono, stereo and matrix mixdown.
		if field(1) != 0 {
			field(size)
		}
	}
	bits := large*5 + small*4
	for ; bits > 16; bits -= 16 {
		field(16)
	}
	field(bits)
	w.Align()
	r.Align()
	for comment := field(8); comment > 0; comment-- {
		field(8)
	}
}
