// Deblocking of one H.264 edge
// Copyright (c) 2003-2011 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libavcodec/h264dsp_template.c in FFmpeg 9.1.

package h264

import "github.com/avsuite-go/ffmpeg/avcodec/intra"

// edge is a line between two blocks. The filter changes the samples on its two sides.
type edge struct {
	at     int // The position of the first sample after the edge.
	across int // The distance between two samples across the edge.
	along  int // The distance between two samples along the edge.
	run    int // The number of samples for each of the four strengths.
}

// limits are the thresholds of the filter, for the depth of the samples.
type limits struct {
	alpha, beta int32
	strengths   [4]int32 // The largest change of a sample. If it is negative, the filter ignores this part.
}

// distance returns the absolute difference.
//
// Parameters:
//   - a, b: the two values.
func distance(a, b int32) int32 {
	if a < b {
		return b - a
	}
	return a - b
}

// between limits a value to a symmetrical range.
//
// Parameters:
//   - v: the value.
//   - most: the largest absolute value.
func between(v, most int32) int32 { return min(max(v, -most), most) }

// deblockLuma filters an edge of luma with a usual strength.
//
// Parameters:
//   - pix: the plane.
//   - e: the edge.
//   - l: the thresholds.
//   - most: the largest value of a sample.
func deblockLuma[P intra.Sample](pix []P, e edge, l *limits, most int32) {
	at, step := e.at, e.across
	for _, strength := range l.strengths {
		if strength < 0 {
			at += e.run * e.along
			continue
		}
		for range e.run {
			p0, p1 := int32(pix[at-step]), int32(pix[at-2*step])
			q0, q1 := int32(pix[at]), int32(pix[at+step])
			if distance(p0, q0) < l.alpha && distance(p1, p0) < l.beta && distance(q1, q0) < l.beta {
				p2, q2 := int32(pix[at-3*step]), int32(pix[at+2*step])
				most0 := strength
				middle := (p0 + q0 + 1) >> 1
				if distance(p2, p0) < l.beta {
					pix[at-2*step] = P(p1 + between((p2+middle)>>1-p1, strength))
					most0++
				}
				if distance(q2, q0) < l.beta {
					pix[at+step] = P(q1 + between((q2+middle)>>1-q1, strength))
					most0++
				}
				delta := between(((q0-p0)*4+p1-q1+4)>>3, most0)
				pix[at-step] = P(intra.Clip(p0+delta, most))
				pix[at] = P(intra.Clip(q0-delta, most))
			}
			at += e.along
		}
	}
}

// deblockLumaStrong filters an edge of luma next to a macroblock without motion.
//
// Parameters: refer to [deblockLuma].
func deblockLumaStrong[P intra.Sample](pix []P, e edge, l *limits) {
	at, step := e.at, e.across
	for range 4 * e.run {
		p0, p1 := int32(pix[at-step]), int32(pix[at-2*step])
		q0, q1 := int32(pix[at]), int32(pix[at+step])
		if distance(p0, q0) < l.alpha && distance(p1, p0) < l.beta && distance(q1, q0) < l.beta {
			p2, q2 := int32(pix[at-3*step]), int32(pix[at+2*step])
			flat := distance(p0, q0) < l.alpha>>2+2
			if flat && distance(p2, p0) < l.beta {
				p3 := int32(pix[at-4*step])
				pix[at-step] = P((p2 + 2*p1 + 2*p0 + 2*q0 + q1 + 4) >> 3)
				pix[at-2*step] = P((p2 + p1 + p0 + q0 + 2) >> 2)
				pix[at-3*step] = P((2*p3 + 3*p2 + p1 + p0 + q0 + 4) >> 3)
			} else {
				pix[at-step] = P((2*p1 + p0 + q1 + 2) >> 2)
			}
			if flat && distance(q2, q0) < l.beta {
				q3 := int32(pix[at+3*step])
				pix[at] = P((p1 + 2*p0 + 2*q0 + 2*q1 + q2 + 4) >> 3)
				pix[at+step] = P((p0 + q0 + q1 + q2 + 2) >> 2)
				pix[at+2*step] = P((2*q3 + 3*q2 + q1 + q0 + p0 + 4) >> 3)
			} else {
				pix[at] = P((2*q1 + q0 + p1 + 2) >> 2)
			}
		}
		at += e.along
	}
}

// deblockChroma filters an edge of chroma with a usual strength.
//
// Parameters: refer to [deblockLuma].
func deblockChroma[P intra.Sample](pix []P, e edge, l *limits, most int32) {
	at, step := e.at, e.across
	for _, strength := range l.strengths {
		if strength < 0 {
			at += e.run * e.along
			continue
		}
		for range e.run {
			p0, p1 := int32(pix[at-step]), int32(pix[at-2*step])
			q0, q1 := int32(pix[at]), int32(pix[at+step])
			if distance(p0, q0) < l.alpha && distance(p1, p0) < l.beta && distance(q1, q0) < l.beta {
				delta := between(((q0-p0)*4+p1-q1+4)>>3, strength+1)
				pix[at-step] = P(intra.Clip(p0+delta, most))
				pix[at] = P(intra.Clip(q0-delta, most))
			}
			at += e.along
		}
	}
}

// deblockChromaStrong filters an edge of chroma next to a macroblock without motion.
//
// Parameters: refer to [deblockLuma].
func deblockChromaStrong[P intra.Sample](pix []P, e edge, l *limits) {
	at, step := e.at, e.across
	for range 4 * e.run {
		p0, p1 := int32(pix[at-step]), int32(pix[at-2*step])
		q0, q1 := int32(pix[at]), int32(pix[at+step])
		if distance(p0, q0) < l.alpha && distance(p1, p0) < l.beta && distance(q1, q0) < l.beta {
			pix[at-step] = P((2*p1 + p0 + q1 + 2) >> 2)
			pix[at] = P((2*q1 + q0 + p1 + 2) >> 2)
		}
		at += e.along
	}
}
