// Stream format of parametric stereo in AAC
// Copyright (c) 2010 Alex Converse <alex.converse@gmail.com>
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

// Ported to Go from libavcodec/aacps_common.c in FFmpeg 9.1.

package aac

import "github.com/avsuite-go/ffmpeg/internal/bitio"

const (
	maxGroups          = 34 // The largest number of groups of bands with their own parameters.
	maxStereoEnvelopes = 5
	stereoColumns      = 32 // The number of samples of a band in a frame.
)

// parameterRows contains a parameter for each envelope and each group of bands.
type parameterRows [maxStereoEnvelopes][maxGroups]int8

// stereoStream reads the parameters that make two channels from one.
type stereoStream struct {
	isStarted bool // The decoder has all parameters.

	hasLevels      bool // The channels have different levels.
	isFine         bool // The level differences have small steps.
	levelCount     int
	hasCoherence   bool
	coherenceMode  int
	coherenceCount int
	hasExtension   bool
	hasPhases      bool
	phaseCount     int

	count, lastCount int                         // The number of envelopes in this frame and in the last one.
	borders          [maxStereoEnvelopes + 1]int // The last sample of the envelope before each border.
	levels           parameterRows
	coherences       parameterRows
	phases           parameterRows // The phase differences between the channels.
	commonPhases     parameterRows // The phase differences between the input and the first channel.

	isWide, wasWide bool // This frame and the last one have 34 groups, and not 20.
}

// These are the positions in stereoLengths. The next number of the first four is for differences between bands or times.
const (
	bookLevelsFine = iota
	_
	bookLevels
	_
	bookCoherence
	_
	bookPhases
	_
	bookCommonPhases
	_
)

// stereoBooks contains the codebooks. Each second codebook is for the differences between two envelopes.
var stereoBooks = func() (books [len(stereoLengths)]*bitio.VLC) {
	for i, lengths := range stereoLengths {
		codes, size, center := bitio.CodesFromLengths(lengths, stereoSymbols[i]), 9, len(lengths)/2
		if i >= bookPhases {
			size, center = 5, 0
		}
		for j := range codes {
			codes[j].Symbol -= int32(center)
		}
		books[i] = bitio.MustVLC(size, codes)
	}
	return books
}()

// groupCounts and phaseCounts contain the numbers of groups for each mode.
var (
	groupCounts = [6]int{10, 20, 34, 10, 20, 34}
	phaseCounts = [6]int{5, 11, 17, 5, 11, 17}
)

// read reads the parameters for a frame.
//
// Parameters:
//   - r: the stream.
//   - left: the number of bits that the data can have.
//
// The result is the number of bits that the function used. If the data is not correct, the stereo stops until the next
// header.
func (s *stereoStream) read(r *bitio.Reader, left int) int {
	copied := *r
	start := limitedPosition(r)
	if s.readFrame(&copied) {
		if used := limitedPosition(&copied) - start; used <= left {
			r.Skip(used)
			return used
		}
	}
	s.isStarted = false
	s.levels, s.coherences, s.phases, s.commonPhases = parameterRows{}, parameterRows{}, parameterRows{}, parameterRows{}
	r.Skip(left)
	return left
}

// limitedPosition returns the number of bits before the position. The reader of FFmpeg stops 8 bits after the end of the
// data, thus damaged data does not use more bits than that.
//
// Parameters:
//   - r: the stream.
func limitedPosition(r *bitio.Reader) int { return r.Position() + min(r.Left()+8, 0) }

// readFrame reads the parameters for a frame.
//
// Parameters:
//   - r: the stream.
//
// The result is false if the data is not correct.
func (s *stereoStream) readFrame(r *bitio.Reader) bool {
	hasHeader := r.Flag()
	if hasHeader && !s.readHeader(r) {
		return false
	}
	if !s.readBorders(r) {
		return false
	}

	if !s.hasLevels {
		s.levels = parameterRows{}
	} else {
		book := bookLevels
		if s.isFine {
			book = bookLevelsFine
		}
		for i := range s.count {
			if !s.readRow(r, &s.levels, i, s.levelCount, book, 0, s.isLevel) {
				return false
			}
		}
	}
	if !s.hasCoherence {
		s.coherences = parameterRows{}
	} else {
		for i := range s.count {
			if !s.readRow(r, &s.coherences, i, s.coherenceCount, bookCoherence, 0, isCoherence) {
				return false
			}
		}
	}
	if s.hasExtension && !s.readExtension(r) {
		return false
	}

	if s.count == 0 || s.borders[s.count] < stereoColumns-1 {
		if !s.extend() {
			return false
		}
	}
	s.wasWide = s.isWide
	if s.hasLevels || s.hasCoherence {
		s.isWide = s.hasLevels && s.levelCount == maxGroups || s.hasCoherence && s.coherenceCount == maxGroups
	}
	if !s.hasPhases {
		s.phases, s.commonPhases = parameterRows{}, parameterRows{}
	}
	if hasHeader {
		s.isStarted = true
	}
	return true
}

// readHeader reads the parameters that do not change in most frames.
//
// Parameters:
//   - r: the stream.
//
// The result is false if the data is not correct.
func (s *stereoStream) readHeader(r *bitio.Reader) bool {
	if s.hasLevels = r.Flag(); s.hasLevels {
		mode := int(r.Bits(3))
		if mode >= len(groupCounts) {
			return false
		}
		s.isFine, s.levelCount, s.phaseCount = mode > 2, groupCounts[mode], phaseCounts[mode]
	}
	if s.hasCoherence = r.Flag(); s.hasCoherence {
		s.coherenceMode = int(r.Bits(3))
		if s.coherenceMode >= len(groupCounts) {
			return false
		}
		s.coherenceCount = groupCounts[s.coherenceMode]
	}
	s.hasExtension = r.Flag()
	return true
}

// readBorders reads the borders of the envelopes.
//
// Parameters:
//   - r: the stream.
//
// The result is false if the data is not correct.
func (s *stereoStream) readBorders(r *bitio.Reader) bool {
	isVariable := r.Flag()
	s.lastCount, s.count = s.count, int(r.Bits(2))
	s.borders[0] = -1
	if !isVariable {
		s.count = 1 << s.count >> 1 // 0, 1, 2 or 4
		for i := 1; i <= s.count; i++ {
			s.borders[i] = i*stereoColumns/s.count - 1
		}
		return true
	}
	s.count++
	for i := 1; i <= s.count; i++ {
		if s.borders[i] = int(r.Bits(5)); s.borders[i] < s.borders[i-1] {
			return false
		}
	}
	return true
}

// readRow reads the parameters of one envelope.
//
// Parameters:
//   - r: the stream.
//   - rows: the parameters.
//   - i: the number of the envelope.
//   - count: the number of groups.
//   - book: the number of the codebook for differences between groups.
//   - mask: the bits of the parameters that are applicable, or 0 for all bits.
//   - isValid: examines a parameter.
//
// The result is false if a parameter is not correct.
func (s *stereoStream) readRow(r *bitio.Reader, rows *parameterRows, i, count, book, mask int, isValid func(int8) bool) bool {
	isTimeCoded := r.Flag()
	last := &rows[max(i-1, 0)]
	if isTimeCoded {
		book++
		if i == 0 {
			last = &rows[max(s.lastCount-1, 0)]
		}
	}
	value := 0
	for j := range count {
		if isTimeCoded {
			value = int(last[j])
		}
		value += int(r.VLC(stereoBooks[book]))
		if mask != 0 {
			value &= mask
		}
		if rows[i][j] = int8(value); !isValid(rows[i][j]) {
			return false
		}
	}
	return true
}

// isLevel tells if a level difference is correct.
//
// Parameters:
//   - v: the level difference.
func (s *stereoStream) isLevel(v int8) bool {
	if s.isFine {
		return v >= -15 && v <= 15
	}
	return v >= -7 && v <= 7
}

// isCoherence tells if the number of a coherence is correct.
//
// Parameters:
//   - v: the number.
func isCoherence(v int8) bool { return v >= 0 && v < coherences }

// readExtension reads the extensions, which can contain phases.
//
// Parameters:
//   - r: the stream.
//
// The result is false if the data is not correct.
func (s *stereoStream) readExtension(r *bitio.Reader) bool {
	left := int(r.Bits(4))
	if left == 15 {
		left += int(r.Bits(8))
	}
	for left *= 8; left > 7; {
		start := limitedPosition(r)
		id := r.Bits(2)
		if id == 0 {
			if s.hasPhases = r.Flag(); s.hasPhases {
				isValid := func(int8) bool { return true }
				for i := range s.count {
					s.readRow(r, &s.phases, i, s.phaseCount, bookPhases, 7, isValid)
					s.readRow(r, &s.commonPhases, i, s.phaseCount, bookCommonPhases, 7, isValid)
				}
			}
			r.Skip(1)
		}
		left -= max(limitedPosition(r)-start, 2)
	}
	if left < 0 {
		return false
	}
	r.Skip(left)
	return true
}

// extend adds an envelope that continues to the end of the frame.
//
// The result is false if the parameters for it are not correct.
func (s *stereoStream) extend() bool {
	source := s.count - 1
	if s.count == 0 {
		source = s.lastCount - 1
	}
	if source >= 0 && source != s.count {
		if s.hasLevels {
			s.levels[s.count] = s.levels[source]
		}
		if s.hasCoherence {
			s.coherences[s.count] = s.coherences[source]
		}
		if s.hasPhases {
			s.phases[s.count], s.commonPhases[s.count] = s.phases[source], s.commonPhases[source]
		}
	}
	for i := range s.levelCount { // As in FFmpeg, this is also the number of the coherences.
		if s.hasLevels && !s.isLevel(s.levels[s.count][i]) || s.hasCoherence && !isCoherence(s.coherences[s.count][i]) {
			return false
		}
	}
	s.count++
	s.borders[s.count] = stereoColumns - 1
	return true
}
