// The macroblocks that a damaged stream does not have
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

// Ported to Go from libavcodec/error_resilience.c in FFmpeg 9.1.

// Package conceal repairs the parts of a picture that are damaged or absent in the stream. It is for the codecs that make
// a picture from macroblocks of 16x16 samples.
//
// A decoder tells [Status] which macroblocks each slice contains. If some of them are damaged, [Repair] makes them from the
// correct macroblocks around them, or from the previous picture.
package conceal

import "math/bits"

// Parts selects some of the parts of a macroblock. Most codecs write a complete macroblock after the other. Others write the
// parts of all macroblocks of a slice after each other, and a slice can then contain some correct parts.
type Parts uint8

const (
	Texture Parts = 1 << iota // All coefficients except the mean values.
	Means                     // The mean values of the blocks.
	Motion                    // The vectors.

	Everything = Texture | Means | Motion
	partCount  = 3
)

// state tells what the decoder knows about a macroblock. The lowest bits are the damaged [Parts]: the decoder found an error, or
// has no data.
type state uint8

const (
	damaged state = state(Everything)
	ends    state = damaged << partCount // For each part, a slice ends here.
	starts  state = 1 << (2 * partCount) // A slice starts here.
)

// Status has the state of each macroblock in a picture. The number of a macroblock is its position from the top left, row
// after row.
type Status struct {
	// Skipped shows the macroblocks for which the stream has no data, because they are the same as in the previous picture.
	// The decoder does not count them in the distance to an error. The slice is nil for codecs without this property.
	Skipped []bool
	// Partitioned shows that the slices of the picture contain the parts of the macroblocks after each other.
	Partitioned bool

	width, height int
	states        []state
	missing       int  // The number of parts of macroblocks that no slice contains.
	broken        bool // A slice has an error, or does not start where the previous one ends.
}

// Start prepares for a new picture. All macroblocks are absent.
//
// Parameters:
//   - width, height: the size of the picture in macroblocks.
func (s *Status) Start(width, height int) {
	if count := width * height; len(s.states) != count {
		s.states = make([]state, count)
	}
	s.width, s.height = width, height
	for i := range s.states {
		s.states[i] = starts | damaged | ends
	}
	s.missing, s.broken = partCount*len(s.states), false
}

// AddSlice stores the result of a slice.
//
// Parameters:
//   - first: the number of the first macroblock.
//   - last: the number of the last macroblock, or of the macroblock with the error.
//   - failed: the decoder found an error.
func (s *Status) AddSlice(first, last int, failed bool) {
	if failed {
		s.AddParts(first, last, 0, Everything)
	} else {
		s.AddParts(first, last, Everything, 0)
	}
}

// AddParts stores the result of some parts of a slice.
//
// Parameters:
//   - first, last: refer to [Status.AddSlice].
//   - complete: the parts that end at the last macroblock.
//   - failed: the parts with an error.
func (s *Status) AddParts(first, last int, complete, failed Parts) {
	count := len(s.states)
	first, last = min(max(first, 0), count-1), min(max(last, 0), count)
	if first > last {
		return
	}
	known := state(complete | failed)
	keep := ^(known | known<<partCount | starts)
	for i := first; i < min(last+1, count); i++ {
		s.states[i] &= keep
	}
	s.missing -= (last - first + 1) * bits.OnesCount8(uint8(known))
	s.broken = s.broken || failed != 0 || last == count
	if last < count {
		s.states[last] |= state(failed) | state(complete)<<partCount
	}
	s.states[first] |= starts
	s.broken = s.broken || first > 0 && s.states[first-1]&^starts != ends
}

// Damaged tells if the picture needs a repair.
func (s *Status) Damaged() bool { return s.broken || s.missing != 0 }

// Broken tells if a slice has an error, or does not start where the previous one ends.
func (s *Status) Broken() bool { return s.broken }

// OnlyLastRowMissing tells if the slices contain all macroblocks except the last row.
func (s *Status) OnlyLastRowMissing() bool {
	if s.broken || s.missing != partCount*s.width {
		return false
	}
	for _, v := range s.states[len(s.states)-s.width:] {
		if v != starts|damaged|ends {
			return false
		}
	}
	return true
}

// These are the numbers of macroblocks before an error that are possibly also incorrect.
const (
	hiddenErrors            = 50
	hiddenPartitionedErrors = 100
)

// spread marks all macroblocks that are possibly incorrect.
func (s *Status) spread() {
	for part := state(1); part < 1<<partCount; part <<= 1 {
		s.closeSlices(part)
	}
	if s.Partitioned {
		s.compareParts()
	}
	for part := state(1); part < 1<<partCount; part <<= 1 {
		s.spreadBack(part)
	}
	// All macroblocks after an error are damaged, up to the next slice.
	var found state
	for i, old := range s.states {
		if old&starts != 0 {
			found = 0
		}
		found |= old & damaged
		s.states[i] |= found
		if !s.Partitioned && s.states[i]&damaged != 0 {
			s.states[i] |= damaged
		}
	}
}

// closeSlices marks a slice without an end as damaged from its last known macroblock.
//
// Parameters:
//   - part: the bit of the part.
func (s *Status) closeSlices(part state) {
	complete := false
	for i := len(s.states) - 1; i >= 0; i-- {
		old := s.states[i]
		complete = complete || old&(part|part<<partCount) != 0
		if !complete {
			s.states[i] |= part
		}
		if old&starts != 0 {
			complete = false
		}
	}
}

// compareParts marks the texture of a slice as damaged where it is shorter than the other parts.
func (s *Status) compareParts() {
	const texture, others = state(Texture), state(Means | Motion)
	complete := false
	for i := len(s.states) - 1; i >= 0; i-- {
		old := s.states[i]
		complete = complete && old&(texture<<partCount) == 0 || old&(others<<partCount|texture) != 0
		if !complete {
			s.states[i] |= texture
		}
		if old&starts != 0 {
			complete = false
		}
	}
}

// spreadBack marks the macroblocks before an error as damaged. The decoder usually finds an error late.
//
// Parameters:
//   - part: the bit of the part.
func (s *Status) spreadBack(part state) {
	limit := hiddenErrors
	if s.Partitioned {
		limit = hiddenPartitionedErrors
	}
	distance := limit
	for i := len(s.states) - 1; i >= 0; i-- {
		old := s.states[i]
		if s.Skipped == nil || !s.Skipped[i] {
			distance++
		}
		if old&part != 0 {
			distance = 0
		}
		if distance < limit {
			s.states[i] |= part
		}
		if old&starts != 0 {
			distance = limit
		}
	}
}

// isDamaged tells if a macroblock is damaged.
//
// Parameters:
//   - mb: the number of the macroblock.
//   - parts: the parts. The result is true if one of them is damaged.
func (s *Status) isDamaged(mb int, parts Parts) bool { return s.states[mb]&state(parts) != 0 }

// isLost tells if a macroblock has no correct mean values and no correct vectors. Its type is not known then.
//
// Parameters:
//   - mb: the number of the macroblock.
func (s *Status) isLost(mb int) bool { return s.isDamaged(mb, Means) && s.isDamaged(mb, Motion) }
