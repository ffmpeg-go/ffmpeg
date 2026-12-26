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

// Ported to Go from libavcodec/vorbisdsp.c in FFmpeg 9.1.

package vorbis

import "github.com/avsuite-go/ffmpeg/internal/kernel"

// uncouple converts the magnitudes and the angles of two channels to their values. The slices have the same length.
var uncouple = kernel.New(uncouplePlain)

// uncouplePlain is the plain version of [uncouple].
//
// Parameters:
//   - magnitudes, angles: the values. After the call, they are the values of the first channel and of the second channel.
func uncouplePlain(magnitudes, angles []float32) {
	angles = angles[:len(magnitudes)]
	for i, magnitude := range magnitudes {
		angle := angles[i]
		change := angle // The change goes in the direction of zero or away from it.
		if !(magnitude > 0) {
			change = -angle
		}
		if angle > 0 {
			angles[i] = magnitude - change
		} else {
			magnitudes[i], angles[i] = magnitude+change, magnitude
		}
	}
}
