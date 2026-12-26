// Loop filter of VP7 and VP8
// Copyright (C) 2010 David Conrad
// Copyright (C) 2010 Ronald S. Bultje
// Copyright (C) 2010 Fiona Glaser
// Copyright (C) 2012 Daniel Kang
// Copyright (C) 2014 Peter Ross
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

// Ported to Go from libavcodec/vp8.c and vp8dsp.c in FFmpeg 9.1.

package vp8

import "github.com/avsuite-go/ffmpeg/internal/kernel"

// limits has the properties of the filter for an edge.
type limits struct {
	edge     int32 // The filter does not change larger steps at the edge.
	inside   int32 // The filter does not change larger steps near the edge.
	high     int32 // The filter changes fewer pixels if there is a larger step near the edge.
	isOld    bool  // Use the rules of VP7.
	isSimple bool  // Ignore the fields inside and high.
	isOuter  bool  // The edge is between two macroblocks.
}

// edgeFilter makes the step at an edge smaller. The edge has 16 pixels.
//
// Parameters:
//   - a, b: the pixels for the first and the second half of the edge. They start four pixels before the edge.
//   - across: the distance between two pixels in the direction across the edge.
//   - along: the distance between two pixels in the direction of the edge.
//   - l: the limits.
type edgeFilter func(a, b []uint8, across, along int, l *limits)

// filterEdge is the table of the versions of [edgeFilter].
var filterEdge = kernel.New[edgeFilter](filterEdgePlain)

// filterEdgePlain is the plain version of [edgeFilter].
//
// Parameters: refer to edgeFilter.
func filterEdgePlain(a, b []uint8, across, along int, l *limits) {
	for i := range 8 {
		filterLine(a[i*along:], across, l)
	}
	for i := range 8 {
		filterLine(b[i*along:], across, l)
	}
}

// size returns the absolute value of a number.
func size(v int32) int32 { return max(v, -v) }

// limitSigned limits a number to the range of a byte with a sign.
func limitSigned(v int32) int32 { return min(max(v, -128), 127) }

// filterLine filters the pixels on a line across an edge.
//
// Parameters:
//   - pix: the pixels.
//   - step: the distance between two pixels.
//   - l: the limits.
func filterLine(pix []uint8, step int, l *limits) {
	pix = pix[:7*step+1]
	var p [8]int32
	for i := range p {
		p[i] = int32(pix[i*step])
	}
	jump := size(p[3] - p[4])
	if !l.isOld {
		jump = 2*jump + size(p[2]-p[5])>>1
	}
	if jump > l.edge {
		return
	}
	isHigh := true
	if !l.isSimple {
		near := max(size(p[2]-p[3]), size(p[5]-p[4]))
		if max(near, size(p[0]-p[1]), size(p[1]-p[2]), size(p[7]-p[6]), size(p[6]-p[5])) > l.inside {
			return
		}
		isHigh = near > l.high
	}
	set := func(i int, v int32) { pix[i*step] = clip(v) }
	change := 3 * (p[4] - p[3])
	if isHigh || l.isOuter {
		change += limitSigned(p[2] - p[5])
	}
	change = limitSigned(change)
	if !isHigh && l.isOuter {
		for i := range int32(3) {
			v := ((27-9*i)*change + 63) >> 7
			set(int(3-i), p[3-i]+v)
			set(int(4+i), p[4+i]-v)
		}
		return
	}

	after := min(change+4, 127) >> 3
	before := min(change+3, 127) >> 3
	if l.isOld {
		before = after
		if change&7 == 4 {
			before--
		}
	}
	set(3, p[3]+before)
	set(4, p[4]-after)
	if !isHigh {
		after = (after + 1) >> 1
		set(2, p[2]+after)
		set(5, p[5]-after)
	}
}

// strength returns the level of the filter for a macroblock.
//
// Parameters:
//   - m: the macroblock.
func (d *decoder) strength(m *macroblock) int {
	level := d.level
	if d.isSegmented {
		level = d.segmentLevel[m.segment]
		if !d.isAbsolute {
			level += d.level
		}
	}
	if d.hasChanges {
		level += d.frameChange[m.reference] + d.modeChange[m.mode]
	}
	return min(max(level, 0), 63)
}

// setLimits calculates the limits for the edges of a macroblock.
//
// Parameters:
//   - level: the strength of the filter.
//
// The results are for the edges between macroblocks, for the other edges of luma, and for the other edges of chroma.
func (d *decoder) setLimits(level int) (outer, inner, chroma limits) {
	inside := level
	if d.sharpness > 0 {
		inside = min(inside>>((d.sharpness+3)>>2), 9-d.sharpness)
	}
	inside = max(inside, 1)
	high := 0
	switch {
	case level >= 40:
		high = 2
	case level >= 15:
		high = 1
	}
	if !d.isKey && level >= 15 {
		high++
		if level < 20 {
			high = 1
		}
	}

	edge := 2*level + inside
	inner = limits{edge: int32(edge), inside: int32(inside), high: int32(high), isOld: d.rules.isOldFilter, isSimple: d.isSimple}
	outer, chroma = inner, inner
	outer.edge, outer.isOuter = int32(edge+4), !d.isSimple
	if d.rules.isOldFilter && !d.isSimple {
		inner.edge, chroma.edge, outer.edge = int32(level), int32(2*level), int32(level+2)
	}
	return outer, inner, chroma
}

// filterRow applies the loop filter to a row of macroblocks.
//
// Parameters:
//   - r: the frame.
//   - y: the number of the row.
func (d *decoder) filterRow(r *reference, y int) {
	filter := filterEdge.Best
	luma, u, v := &r.planes[0], r.planes[1].Pix, r.planes[2].Pix
	stride, chromaStride := luma.Stride, r.planes[1].Stride
	var outer, inner, chroma limits
	lastLevel := -1
	line := d.row(y)
	for x := range line {
		m := &line[x]
		level := d.strength(m)
		if level == 0 {
			continue
		}
		if level != lastLevel {
			outer, inner, chroma = d.setLimits(level)
			lastLevel = level
		}
		at, chromaAt := 16*(y*stride+x), 8*(y*chromaStride+x)

		// columns filters the edges between the columns, and rows the edges between the rows. The parameter is the position in the
		// macroblock.
		columns := func(i int, l, chroma *limits) {
			pix := luma.Pix[at+i-4:]
			filter(pix, pix[8*stride:], 1, stride, l)
			if chroma != nil {
				filter(u[chromaAt+i-4:], v[chromaAt+i-4:], 1, chromaStride, chroma)
			}
		}
		rows := func(i int, l, chroma *limits) {
			pix := luma.Pix[at+(i-4)*stride:]
			filter(pix, pix[8:], stride, 1, l)
			if chroma != nil {
				filter(u[chromaAt+(i-4)*chromaStride:], v[chromaAt+(i-4)*chromaStride:], chromaStride, 1, chroma)
			}
		}
		outerChroma, innerChroma := &outer, &chroma
		if d.isSimple {
			outerChroma, innerChroma = nil, nil
		}
		// between filters the edges in the macroblock.
		between := func(direction func(i int, l, chroma *limits)) {
			direction(4, &inner, innerChroma)
			direction(8, &inner, nil)
			direction(12, &inner, nil)
		}

		hasInner := d.rules.isOldFilter || !m.skip || m.mode == modeSmall || m.mode == modeSplit
		if x > 0 {
			columns(0, &outer, outerChroma)
		}
		isLate := d.rules.isOldFilter && !d.isSimple // VP7 has a different sequence.
		if hasInner && !isLate {
			between(columns)
		}
		if y > 0 {
			rows(0, &outer, outerChroma)
		}
		if hasInner {
			between(rows)
			if isLate {
				between(columns)
			}
		}
	}
}
