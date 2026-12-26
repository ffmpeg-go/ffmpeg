// search for equal parts of videos with the MPEG-7 signature
// Copyright (c) 2017 Gerion Entrup
//
// This file is part of ffmpeg-go.
//
// ffmpeg-go is free software; you can redistribute it and/or modify
// it under the terms of the GNU General Public License as published by
// the Free Software Foundation; either version 2 of the License, or
// (at your option) any later version.
//
// ffmpeg-go is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU General Public License for more details.

// Ported to Go from libavfilter/signature_lookup.c in FFmpeg 9.1.

package picture

import "math/bits"

// signatureMatcher finds equal parts of two streams.
type signatureMatcher struct {
	wordLimit  int     // Two sets of words with a larger distance are different.
	wordsLimit int     // Two segments with a larger total distance are different.
	frameLimit int     // Two frames with a larger distance are different.
	least      int     // The number of frames in a sequence that is long enough. Zero permits all lengths.
	goodShare  float64 // The part of the frames in a sequence that must be almost equal.
}

// signatureMatch is a sequence of frames that is in the two streams.
type signatureMatch struct {
	framePair         // Two equal frames in the sequence.
	ratio     int     // The number of frames in the second stream for each frame in the first stream.
	frames    int     // The number of frames.
	mean      float64 // The mean distance of the frames.
	whole     bool    // The sequence starts and ends together with a stream.
}

// framePair is a frame of the first stream and a frame of the second stream.
type framePair struct{ first, second, distance int }

// compare finds the best sequence that is in the two streams.
//
// Parameters:
//   - first, second: the streams.
//   - mode: tells when to stop.
func (m *signatureMatcher) compare(first, second *signedStream, mode signatureMode) (best signatureMatch, found bool) {
	best.mean = 99999
	for i := range first.segments {
		for j := range second.segments {
			a, b := &first.segments[i], &second.segments[j]
			if !m.similar(a, b) {
				continue
			}
			search := sequenceSearch{signatureMatcher: m, first: first.frames, second: second.frames, step: 1, count: 1}
			for _, candidate := range m.candidates(first.frames[a.first:], second.frames[b.first:]) {
				candidate.first += a.first
				candidate.second += b.first
				if search.extend(&candidate) && (candidate.mean < best.mean || candidate.whole || mode == signatureFast) {
					best, found = candidate, true
					if best.whole || mode == signatureFast {
						break
					}
				}
			}
			if best.whole {
				return best, true
			}
		}
	}
	return best, found
}

// similar tells if two segments have almost the same words.
//
// Parameters:
//   - a, b: the segments.
func (m *signatureMatcher) similar(a, b *signatureSegment) bool {
	const one, mostDifferent = 1 << 16, signatureWords / 2
	total, different := 0, 0
	for i := range a.sets {
		common, all := 0, 0
		for j, v := range a.sets[i] {
			common += bits.OnesCount8(v & b.sets[i][j])
			all += bits.OnesCount8(v | b.sets[i][j])
		}
		distance := one - one*common/all
		if distance >= m.wordLimit {
			different++
		}
		if total += distance; different > mostDifferent || total > m.wordsLimit {
			return false
		}
	}
	return true
}

// digitDistances has the distance between each pair of bytes in a signature. It is the sum of the differences of their elements.
var digitDistances = func() (table [243][243]uint8) {
	for i := range table {
		for j := range table[i] {
			for a, b := i, j; a > 0 || b > 0; a, b = a/3, b/3 {
				table[i][j] += uint8(max(a%3-b%3, b%3-a%3))
			}
		}
	}
	return table
}()

// distance returns the number of steps between the signatures of two frames.
//
// Parameters:
//   - other: the second frame.
func (f *frameSignature) distance(other *frameSignature) (sum int) {
	for i, v := range f.elements {
		sum += int(digitDistances[v][other.elements[i]])
	}
	return sum
}

// candidates finds pairs of equal frames at the start of two lists. Two pairs define a line: the ratio of the frame rates is its slope,
// and the difference of the times is its offset. The function returns the lines that occur most frequently.
//
// Parameters:
//   - first, second: the frames.
func (m *signatureMatcher) candidates(first, second []frameSignature) (matches []signatureMatch) {
	const slopes = 2
	type line struct {
		framePair // The pair with the smallest distance.
		score     int
	}
	var lines [slopes][2 * segmentLength]line // The indexes are the slope minus 1, and the offset plus segmentLength.
	groups, best := m.equalFrames(first, second), 0
	for i, group := range groups {
		for _, a := range group {
			for j := i + 1; j < len(groups); j++ {
				for _, b := range groups[j] {
					slope := (b.second - a.second) / (j - i) // FFmpeg also calculates this as an integer.
					if slope < 1 || slope > slopes || a.second-slope*i <= -segmentLength {
						continue
					}
					l := &lines[slope-1][a.second-slope*i+segmentLength]
					nearest := b
					if a.distance < b.distance {
						nearest = a
					}
					if l.score == 0 || nearest.distance < l.distance {
						l.framePair = nearest
					}
					l.score++
					best = max(best, l.score)
				}
			}
		}
	}
	for i := range lines {
		// As in FFmpeg, only lines with a negative offset are candidates.
		for _, l := range lines[i][:segmentLength] {
			if l.score > int(0.7*float64(best)) {
				matches = append(matches, signatureMatch{framePair: l.framePair, ratio: i + 1})
			}
		}
	}
	return matches
}

// equalFrames finds, for each frame of the first list, the frames of the second list with the smallest distance. It uses only the frames of
// one segment, and does not use the last frame of a list.
//
// Parameters:
//   - first, second: the frames.
func (m *signatureMatcher) equalFrames(first, second []frameSignature) [][]framePair {
	groups := make([][]framePair, min(segmentLength, len(first)-1))
	for i := range groups {
		smallest := m.frameLimit
		for j := range min(segmentLength, len(second)-1) {
			distance := first[i].distance(&second[j])
			if distance < smallest {
				smallest, groups[i] = distance, groups[i][:0]
			}
			if distance == smallest && distance < m.frameLimit {
				groups[i] = append(groups[i], framePair{i, j, distance})
			}
		}
	}
	return groups
}

// sequenceSearch finds the length of the sequences in two streams. As in FFmpeg, the numbers include the frames of the candidates that it
// examined before.
type sequenceSearch struct {
	*signatureMatcher
	first, second []frameSignature
	step          int // The direction, 1 or -1.
	count         int // The number of steps, and one more for the first frame.
	examined      int
	good          int    // The number of frames that are almost equal.
	plain         [2]int // The number of good frames in each stream that have no contrast.
	distance      int    // The sum of the distances of the good frames.
	bad           int    // The number of bad frames after the last good frame.
	start, end    bool   // The search came to the start or to the end of a stream.
}

// extend follows a sequence in the two directions. It returns false if the sequence is not good enough.
//
// Parameters:
//   - match: the candidate. The function sets its last fields.
func (s *sequenceSearch) extend(match *signatureMatch) bool {
	const mostBad = 2
	i, j := match.framePair.first, match.framePair.second
	// move goes to the next frames in the present direction.
	move := func() bool {
		nextI, nextJ := i+s.step, j+s.step*match.ratio
		if min(nextI, nextJ) < 0 || nextI >= len(s.first) || nextJ >= len(s.second) {
			return false
		}
		i, j = nextI, nextJ
		s.count++
		return true
	}
	// turn goes back to the first pair and changes the direction.
	turn := func() { i, j, s.step = match.framePair.first, match.framePair.second, -1 }
	for {
		if !s.examinePair(&s.first[i], &s.second[j]) && s.bad > mostBad {
			if s.step < 0 {
				break
			}
			turn()
		}
		s.examined++
		moved := move()
		if !moved && s.step > 0 {
			s.end = true
			turn()
			moved = move()
		}
		if !moved {
			s.start = true
			break
		}
		if s.least != 0 && s.count >= s.least {
			break
		}
	}
	if s.count < s.least || float64(s.good) < s.goodShare*float64(s.examined) || s.good <= 2*max(s.plain[0], s.plain[1]) {
		return false
	}
	match.frames, match.mean, match.whole = s.count, float64(s.distance)/float64(s.good), s.start && s.end
	return true
}

// examinePair compares two frames. It returns true if they are almost equal.
//
// Parameters:
//   - a, b: the frames.
func (s *sequenceSearch) examinePair(a, b *frameSignature) bool {
	distance := a.distance(b)
	if distance > s.frameLimit {
		if a.confidence > 0 || b.confidence > 0 {
			s.bad++
		}
		return false
	}
	s.distance += distance
	s.good++
	s.bad = 0
	for i, frame := range []*frameSignature{a, b} {
		if frame.confidence == 0 {
			s.plain[i]++
		}
	}
	return true
}
