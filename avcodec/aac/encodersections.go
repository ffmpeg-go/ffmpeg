// Selection of the codebooks in the AAC encoder
// Copyright (C) 2008-2009 Konstantin Shishkov
// Copyright (c) 2015 Rostislav Pehlivanov ( atomnuker gmail com )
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

// Ported to Go from libavcodec/aaccoder_trellis.h and libavcodec/aacenctab.h in FFmpeg 9.1.

package aac

import "math"

const (
	// bookCount is the number of codebooks, with the ones for noise and for intensity stereo.
	bookCount = 15

	// impossibleCost is the cost of a codebook that cannot contain a band.
	impossibleCost = 61450
)

// sectionPath is the best way to code all bands up to a band, if this band uses a given codebook.
type sectionPath struct {
	cost     float32 // The number of bits.
	previous int     // The codebook before the run.
	run      int     // The number of bands that use the codebook.
}

// bookAt returns the codebook with a number in the search. The search does not contain the reserved codebook.
//
// Parameters:
//   - i: the number in the search.
func bookAt(i int) bandType {
	if i > int(bandEscape) {
		return bandType(i + 1)
	}
	return bandType(i)
}

// writeSections selects the codebooks for the bands of a group and writes them.
//
// Parameters:
//   - c: the channel.
//   - w: the first window of the group.
func (e *encoder) writeSections(c *codedChannel, w int) {
	runBits := 5
	if c.isShort() {
		runBits = 3
	}
	// longestField is the value that shows that the length of the run continues in the next field.
	longestField := 1<<runBits - 1
	var paths [maxCodedBands + 1][bookCount]sectionPath
	for i := range paths[0] {
		paths[0][i] = sectionPath{cost: float32(runBits + 4), previous: -1}
	}
	bestCost, best := float32(math.Inf(1)), 0
	for b := range c.coded {
		index := w*bandStride + b
		var lengths [bandEscape + 1]float32
		first, last := 0, 0
		if !c.isEmpty[index] {
			first, last = int(c.kinds[index]), bookCount-1
			if first > int(bandEscape) {
				first--
			}
			for i := range int(c.groups[w]) {
				if first > int(bandEscape) {
					break
				}
				at := (w+i)*shortStride + int(c.starts[b])
				e.quantizer.addLengths(&lengths, c.coefficients[at:][:c.width(b)], e.quantizer.powers[at:], c.scales[index],
					bandType(first))
				if first == 0 {
					lengths[0] = 0
				}
			}
		}
		change := bestCost + float32(runBits+4)
		changedFrom := best
		bestCost, best = float32(math.Inf(1)), 0
		for i := range paths[b+1] {
			paths[b+1][i] = sectionPath{cost: impossibleCost, previous: -1}
			if i < first || i > last || i > int(bandEscape) && c.kinds[index] != bookAt(i) {
				continue
			}
			bits := float32(0)
			if i <= int(bandEscape) {
				bits = lengths[i]
			}
			before := &paths[b][i]
			stay := before.cost + bits
			if before.run+1 == longestField || before.run+1 == 2*longestField+1 {
				// The length of the run needs one more field. The second value is one too large, as in FFmpeg.
				stay += float32(runBits)
			}
			next := sectionPath{stay, i, before.run + 1}
			if start := change + bits; start < stay {
				next = sectionPath{start, changedFrom, 1}
			}
			paths[b+1][i] = next
			if next.cost < bestCost {
				bestCost, best = next.cost, i
			}
		}
	}
	e.writeRuns(c, w, paths[:c.coded+1], longestField, runBits)
}

// writeRuns writes the result of the search for codebooks.
//
// Parameters:
//   - c: the channel. Its bands get the codebooks.
//   - w: the first window of the group.
//   - paths: the paths for each band.
//   - longestField: the largest value of a field.
//   - runBits: the number of bits in a field.
func (e *encoder) writeRuns(c *codedChannel, w int, paths [][bookCount]sectionPath, longestField, runBits int) {
	at := len(paths) - 1
	book := 0
	for i := range paths[at] {
		if paths[at][i].cost < paths[at][book].cost {
			book = i
		}
	}
	// The paths go from the last band to the first one.
	type section struct{ book, run int }
	var store [maxCodedBands]section
	sections := store[:0]
	for at > 0 {
		run := paths[at][book].run
		sections = append(sections, section{book, run})
		at -= run
		book = paths[at+1][book].previous
	}
	index := w * bandStride
	for i := len(sections) - 1; i >= 0; i-- {
		kind, run := bookAt(sections[i].book), sections[i].run
		e.out.Bits(4, uint32(kind))
		for range run {
			c.kinds[index] = kind
			c.isEmpty[index] = kind == bandZero
			index++
		}
		for ; run >= longestField; run -= longestField {
			e.out.Bits(runBits, uint32(longestField))
		}
		e.out.Bits(runBits, uint32(run))
	}
}
