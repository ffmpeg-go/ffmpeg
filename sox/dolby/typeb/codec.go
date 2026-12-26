// Copyright (C) 2025 Martin Guy <martinwguy@gmail.com>
// based on dolbybcsoftwaredecode by Richard Evans 2018.
//
// This file is part of ffmpeg-go.
//
// ffmpeg-go is free software; you can redistribute it and/or modify
// it under the terms of the GNU General Public License version 2
// as published by the Free Software Foundation.
//
// ffmpeg-go is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU General Public License for more details.

// Ported to Go from libdolbyb/libdolbyb.c, libdolbyb/Mixers.h and libdolbyb/FindOutSmp.c in sox_ng 14.9.0.1.

package typeb

import "math"

// encoded returns the sample that an encoder makes.
//
// Parameters:
//   - in: the sample.
//   - side: the output of the side path.
func encoded(in, side int64) int64 { return (in*6 + side*5) / 6 }

// decoded returns the sample that a decoder makes.
//
// Parameters: refer to encoded.
func decoded(in, side int64) int64 { return (in*6 - side*5) / 6 }

// encoder adds the noise reduction to one channel.
type encoder struct{ *path }

// next processes one sample.
//
// Parameters:
//   - in: the sample.
func (e *encoder) next(in int64) int64 {
	side := e.try(in)
	e.accept(e.trial.slide)
	return encoded(in, side)
}

// decoder removes the noise reduction from one channel.
//
// The side path of a decoder operates on the output of the decoder. The decoder thus searches for the output that gives the
// input again.
type decoder struct {
	*path
	accuracy        int64 // The maximum width of the range that contains the output.
	lastIn, lastOut int64
}

// newDecoder returns a decoder.
//
// Parameters:
//   - p: the side path.
//   - accuracy: the maximum error in steps of a sample with 16 bits.
func newDecoder(p *path, accuracy float64) *decoder {
	return &decoder{path: p, accuracy: max(int64(math.Round(float64(accuracy*float64(volt/sampleUnit)))), 10)}
}

// next processes one sample.
//
// Parameters:
//   - in: the sample.
func (d *decoder) next(in int64) int64 {
	d.search(in)
	side := min(max(d.trial.total, -d.limit), d.limit)
	d.accept(d.trial.total)
	return decoded(in, side)
}

// search finds the output for a sample. The last trial of the side path is the result.
//
// Parameters:
//   - in: the sample.
func (d *decoder) search(in int64) {
	s := bracket{low: -500 * volt, high: 500 * volt}
	guess := d.lastOut + in - d.lastIn
	out := decoded(in, d.try(guess))
	if !d.clipped() {
		guess = out
		out = decoded(in, d.try(guess))
	}
	if !d.clipped() {
		s.remember(guess, out)
	}
	s.update(guess, out)
	for first := true; first || s.high-s.low > d.accuracy; first = false {
		guess = s.next()
		out = decoded(in, d.try(guess))
		if !d.clipped() {
			s.remember(guess, out)
		}
		s.update(guess, out)
	}
	d.lastIn, d.lastOut = in, out
}

// bracket is a range that contains the correct output of a decoder.
type bracket struct {
	low, high int64
	known     int      // The number of guesses in the lists.
	guesses   [2]int32 // The C version also uses 32 bits here, which can cause an overflow. The search then uses the middle.
	results   [2]int32
	lines     int // The number of guesses from a straight line.
}

// remember keeps a guess and its result for the straight line.
//
// Parameters:
//   - guess: the guess.
//   - result: the output of the decoder for this guess.
func (b *bracket) remember(guess, result int64) {
	b.known = min(b.known+1, 2)
	b.guesses[b.known-1], b.results[b.known-1] = int32(guess), int32(result)
}

// update makes the range smaller. The correct output is between a guess and its result.
//
// Parameters: refer to remember.
func (b *bracket) update(guess, result int64) {
	switch {
	case result == guess:
		b.low, b.high = guess-1, guess+1
	case result > guess:
		b.low = guess
		if result < b.high {
			b.high = result + 1
		}
	default:
		b.high = guess
		if result > b.low {
			b.low = result - 1
		}
	}
}

// next returns the next guess. The first two guesses are on the straight line through the known results, if this is possible.
// The other guesses are in the middle of the range.
func (b *bracket) next() int64 {
	guess := b.low + (b.high-b.low)/2
	if b.known == 2 && b.lines < 2 {
		if slope := b.slope(); slope < .95 || slope > 1.05 {
			line := int64(math.Round((float64(slope*float64(b.guesses[0])) - float64(b.results[0])) / (slope - 1)))
			if line > b.low && line < b.high {
				b.lines++
				guess = line
			}
		}
	}
	return max(min(guess, b.high-1), b.low+1)
}

// slope returns the slope of the line through the known results, or 1 if they are not applicable.
func (b *bracket) slope() float64 {
	guess := int64(b.guesses[1]) - int64(b.guesses[0])
	result := int64(b.results[1]) - int64(b.results[0])
	if (guess <= 0 || result <= 0) && max(result, -result) < 20*max(guess, -guess) {
		return float64(result) / float64(guess)
	}
	return 1
}
