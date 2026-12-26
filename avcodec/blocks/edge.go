// Filter for the edges of the blocks
// Copyright (c) 2001 Juan J. Sierralta P
// Copyright (c) 2002-2004 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libavcodec/h263dsp.c in FFmpeg 9.1.

package blocks

// SmoothEdge filters the four pixels that are nearest to an edge, for 8 positions of the edge. It is the filter of H.263.
//
// Parameters:
//   - pixels: the pixels of the plane.
//   - at: the index of the first pixel after the edge.
//   - stride: the distance between two rows.
//   - strength: a step of two times this number stays, because it is a part of the picture.
//   - down: true if the edge is between two rows, and false if it is between two columns.
func SmoothEdge(pixels []byte, at, stride, strength int, down bool) {
	across, along := 1, stride // The distances to the pixel after the edge, and to the next position of the edge.
	if down {
		across, along = stride, 1
	}
	for i := range 8 {
		p := pixels[at+i*along-2*across:][:3*across+1]
		a, b, c, d := int(p[0]), int(p[across]), int(p[2*across]), int(p[3*across])
		change := (a - d + 4*(c-b)) / 8
		switch size := max(change, -change); {
		case size >= 2*strength:
			change = 0
		case change < -strength:
			change = -2*strength - change
		case change >= strength:
			change = 2*strength - change
		}
		p[across], p[2*across] = byte(min(max(b+change, 0), 255)), byte(min(max(c-change, 0), 255))
		limit := max(change, -change) >> 1
		change = min(max((a-d)/4, -limit), limit)
		p[0], p[3*across] = byte(a-change), byte(d+change)
	}
}
