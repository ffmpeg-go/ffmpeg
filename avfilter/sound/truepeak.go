// Limiter for the loudness normalization
// Copyright (c) 2016 Kyle Swanson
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

// Ported to Go from libavfilter/af_loudnorm.c in FFmpeg 9.1.

package sound

import "math"

// limiterState tells what a [truePeakLimiter] does with the next samples.
type limiterState int

const (
	limiterOff     limiterState = iota
	limiterAttack               // The gain decreases before a peak.
	limiterSustain              // The gain is constant.
	limiterRelease              // The gain increases after the last peak.
)

// lookahead is the distance between a new peak and the output, in samples. It is 10 ms at 192 kHz.
const lookahead = 1920

// truePeakLimiter keeps the peaks of delayed sound below a limit.
type truePeakLimiter struct {
	channels int
	ceiling  float64
	buffer   []float64 // The delayed sound.
	position int       // The position of the oldest sample. The next samples replace it.
	first    bool      // This is the first block.

	state           limiterState
	from, to        float64   // The gains at the start and at the end of a change.
	attack, release int       // The lengths of the changes.
	count           int       // The number of samples since the start of the change.
	next            int       // The position of the next sample that gets a gain.
	previous        []float64 // The absolute values of the sample before the search.
}

// after returns a position in the buffer.
//
// Parameters:
//   - position: the start.
//   - samples: the distance from the start. It must be less than the size of the buffer.
func (l *truePeakLimiter) after(position, samples int) int {
	if position += samples * l.channels; position >= len(l.buffer) {
		position -= len(l.buffer)
	}
	return position
}

// findPeak looks for the next peak above the limit.
//
// The result is false if there is no peak. If not, the results are the distance of the peak from the start, its position in
// the buffer, and its absolute value.
//
// Parameters:
//   - offset: the distance of the start from the oldest sample, without the time for the attack.
//   - count: the number of samples to examine.
func (l *truePeakLimiter) findPeak(offset, count int) (distance, position int, value float64, found bool) {
	position = l.after(l.position, offset+lookahead)
	if l.first {
		for c := range l.previous {
			l.previous[c] = math.Abs(l.buffer[position+c-l.channels])
		}
	}
	for n := range count {
		following := l.after(position, 1)
		for c := range l.previous {
			size := math.Abs(l.buffer[position+c])
			if n > 0 && size > l.ceiling && l.previous[c] <= size && math.Abs(l.buffer[following+c]) <= size {
				if !l.highest(position, c, size) {
					continue // FFmpeg does not keep this value for the next comparison.
				}
				frame := l.buffer[position:][:l.channels]
				for c, x := range frame {
					l.previous[c] = math.Abs(x)
				}
				return n, position, peak(frame), true
			}
			l.previous[c] = size
		}
		position = following
	}
	return 0, 0, 0, false
}

// highest tells if the next samples are not larger than a peak.
//
// Parameters:
//   - position, c: the position of the peak and its channel.
//   - size: the absolute value of the peak.
func (l *truePeakLimiter) highest(position, c int, size float64) bool {
	for i := 2; i < 12; i++ {
		if math.Abs(l.buffer[l.after(position, i)+c]) > size {
			return false
		}
	}
	return true
}

// shape changes the gain of samples in the buffer. The field count has the number of samples that are ready.
//
// It returns the number of samples in the block that are ready.
//
// Parameters:
//   - from, to: the gains at the start and at the end.
//   - length: the number of samples between the start and the end.
//   - done, total: the number of samples in the block that are ready, and the size of the block.
func (l *truePeakLimiter) shape(from, to float64, length, done, total int) int {
	for ; l.count < length && done < total; l.count++ {
		gain := from + float64(float64(l.count)/float64(max(1, length-1))*(to-from))
		frame := l.buffer[l.next:][:l.channels]
		for c := range frame {
			frame[c] *= gain
		}
		l.next = l.after(l.next, 1)
		done++
	}
	return done
}

// process writes the oldest samples of the buffer, after it changed their gain.
//
// Parameters:
//   - out: the memory for the samples.
func (l *truePeakLimiter) process(out []float64) {
	total := len(out) / l.channels
	if l.first {
		start := l.buffer[:lookahead*l.channels]
		if loudest := peak(start); loudest > l.ceiling {
			l.to, l.state = l.ceiling/loudest, limiterSustain
			for i := range start {
				start[i] *= l.to
			}
		}
	}
	for done := 0; done < total; {
		done = l.advance(done, total)
	}
	for position := l.position; len(out) > 0; out = out[l.channels:] {
		for c, x := range l.buffer[position:][:l.channels] {
			if math.Abs(x) > l.ceiling {
				x = math.Copysign(l.ceiling, x)
			}
			out[c] = x
		}
		position = l.after(position, 1)
	}
	l.first = false
}

// advance does the work until the next change of the state, or until the end of the block.
//
// It returns the number of samples in the block that are ready.
//
// Parameters:
//   - done, total: the number of samples in the block that are ready, and the size of the block.
func (l *truePeakLimiter) advance(done, total int) int {
	switch l.state {
	case limiterOff:
		distance, position, value, found := l.findPeak(done, total-done)
		if !found {
			return total
		}
		l.count, l.from, l.to, l.state = 0, 1, l.ceiling/value, limiterAttack
		if l.next = position - l.attack*l.channels; l.next < 0 {
			l.next += len(l.buffer)
		}
		return done + distance - l.attack
	case limiterAttack:
		if done = l.shape(l.from, l.to, l.attack, done, total); done < total {
			l.count, l.attack, l.state = 0, lookahead, limiterSustain
		}
	case limiterSustain:
		distance, _, value, found := l.findPeak(done, total)
		switch reduction := l.ceiling / value; {
		case !found:
			l.count, l.from, l.to, l.state = 0, l.to, 1, limiterRelease
		case reduction < l.to:
			l.count, l.from, l.to, l.state = 0, l.to, reduction, limiterAttack
			l.attack = max(2, distance)
		default:
			l.count = 0
			done = l.shape(l.to, l.to, distance, done, total)
		}
	case limiterRelease:
		if done = l.shape(l.from, l.to, l.release, done, total); done < total {
			l.count, l.state = 0, limiterOff
		}
	}
	return done
}
