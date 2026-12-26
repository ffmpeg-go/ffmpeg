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

// Ported to Go from libavcodec/h263.c and libavcodec/h263dsp.c in FFmpeg 9.1.

package mpegenc

import "github.com/ffmpeg-go/ffmpeg/avcodec/mpegtables"

// filterEdges filters the edges of the current macroblock and of the blocks above it. The filter needs the pixels on both sides
// of an edge, thus the last edges of a macroblock wait for the subsequent macroblocks.
func (s *slice) filterEdges() {
	qscale, isLastRow := s.qscale, s.mbY+1 == s.mbHeight
	// luma and chroma filter one edge with 8 pixels. The parameters x and y are a position from the start of the macroblock. The
	// parameter down tells if the filter changes the rows above and below the edge.
	luma := func(x, y, qscale int, down bool) {
		filterPlaneEdge(s.output.planes[0], s.output.at[0]+y*s.stride+x, s.stride, qscale, down)
	}
	chroma := func(y, qscale int, down bool) {
		if s.chromaScales != nil {
			qscale = int(s.chromaScales[qscale])
		}
		for i := 1; i < 3; i++ {
			filterPlaneEdge(s.output.planes[i], s.output.at[i]+y*s.chromaStride, s.chromaStride, qscale, down)
		}
	}

	luma(0, 8, qscale, true)
	luma(8, 8, qscale, true)
	if s.mbY > 0 {
		luma(0, 0, qscale, true)
		luma(8, 0, qscale, true)
		chroma(0, qscale, true)
		above := s.qscales[s.xy-s.mbStride]
		luma(8, -8, above, false)
		if s.mbX > 0 {
			luma(0, -8, above, false)
			chroma(-8, above, false)
		}
	}
	luma(8, 0, qscale, false)
	if isLastRow {
		luma(8, 8, qscale, false)
	}
	if s.mbX > 0 {
		luma(0, 0, qscale, false)
		if isLastRow {
			luma(0, 8, qscale, false)
			chroma(0, qscale, false)
		}
	}
}

// filterPlaneEdge filters the four pixels that are nearest to an edge, for 8 positions of the edge.
//
// Parameters:
//   - pixels: the pixels of the plane.
//   - at: the index of the first pixel after the edge.
//   - stride: the distance between two rows.
//   - qscale: the quantizer.
//   - down: true if the edge is between two rows, and false if it is between two columns.
func filterPlaneEdge(pixels []byte, at, stride, qscale int, down bool) {
	across, along := 1, stride // The distances to the pixel after the edge, and to the next position of the edge.
	if down {
		across, along = stride, 1
	}
	strength := int(mpegtables.EdgeStrengths[qscale])
	for i := range 8 {
		p := pixels[at+i*along-2*across:][:3*across+1]
		a, b, c, d := int(p[0]), int(p[across]), int(p[2*across]), int(p[3*across])
		change := (a - d + 4*(c-b)) / 8
		switch size := absolute(change); {
		case size >= 2*strength:
			change = 0 // The edge is a part of the picture.
		case change < -strength:
			change = -2*strength - change
		case change >= strength:
			change = 2*strength - change
		}
		p[across], p[2*across] = byte(min(max(b+change, 0), 255)), byte(min(max(c-change, 0), 255))
		limit := absolute(change) >> 1
		change = min(max((a-d)/4, -limit), limit)
		p[0], p[3*across] = byte(a-change), byte(d+change)
	}
}
