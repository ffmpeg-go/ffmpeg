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

// state tells what the decoder knows about a macroblock.
type state uint8

const (
	starts  state = 1 << iota // A slice starts here.
	damaged                   // The decoder found an error, or has no data.
	ends                      // A slice ends here.
)

// Status has the state of each macroblock in a picture. The number of a macroblock is its position from the top left, row
// after row.
type Status struct {
	// Skipped shows the macroblocks for which the stream has no data, because they are the same as in the previous picture.
	// The decoder does not count them in the distance to an error. The slice is nil for codecs without this property.
	Skipped []bool

	width, height int
	states        []state
	missing       int  // The number of macroblocks that no slice contains.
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
	s.missing, s.broken = len(s.states), false
}

// AddSlice stores the result of a slice.
//
// Parameters:
//   - first: the number of the first macroblock.
//   - last: the number of the last macroblock, or of the macroblock with the error.
//   - failed: the decoder found an error.
func (s *Status) AddSlice(first, last int, failed bool) {
	count := len(s.states)
	first, last = min(max(first, 0), count-1), min(max(last, 0), count)
	if first > last {
		return
	}
	clear(s.states[first:last])
	s.missing -= last - first + 1
	s.broken = s.broken || failed || last == count
	if last < count {
		s.states[last] = ends
		if failed {
			s.states[last] = damaged
		}
	}
	s.states[first] |= starts
	s.broken = s.broken || first > 0 && s.states[first-1]&^starts != ends
}

// Damaged tells if the picture needs a repair.
func (s *Status) Damaged() bool { return s.broken || s.missing != 0 }

// OnlyLastRowMissing tells if the slices contain all macroblocks except the last row.
func (s *Status) OnlyLastRowMissing() bool {
	if s.broken || s.missing != s.width {
		return false
	}
	for _, v := range s.states[len(s.states)-s.width:] {
		if v != starts|damaged|ends {
			return false
		}
	}
	return true
}

// hiddenErrors is the number of macroblocks before an error that are possibly also incorrect.
const hiddenErrors = 50

// spread marks all macroblocks that are possibly incorrect.
func (s *Status) spread() {
	// A slice without an end is damaged from its last known macroblock.
	complete := false
	for i := len(s.states) - 1; i >= 0; i-- {
		old := s.states[i]
		complete = complete || old&(damaged|ends) != 0
		if !complete {
			s.states[i] |= damaged
		}
		if old&starts != 0 {
			complete = false
		}
	}
	// The decoder usually finds an error late.
	distance := hiddenErrors
	for i := len(s.states) - 1; i >= 0; i-- {
		old := s.states[i]
		if s.Skipped == nil || !s.Skipped[i] {
			distance++
		}
		if old&damaged != 0 {
			distance = 0
		}
		if distance < hiddenErrors {
			s.states[i] |= damaged
		}
		if old&starts != 0 {
			distance = hiddenErrors
		}
	}
	// All macroblocks after an error are damaged, up to the next slice.
	var found state
	for i, old := range s.states {
		if old&starts != 0 {
			found = 0
		}
		found |= old & damaged
		s.states[i] |= found
	}
}

// isDamaged tells if a macroblock is damaged.
//
// Parameters:
//   - mb: the number of the macroblock.
func (s *Status) isDamaged(mb int) bool { return s.states[mb]&damaged != 0 }
