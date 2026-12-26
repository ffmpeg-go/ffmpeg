// Windows Media Audio Voice decoder
//
// Copyright (c) 2009 Ronald S. Bultje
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

// Ported to Go from libavcodec/wmavoice.c in FFmpeg 9.1.

package wmavoice

import (
	"github.com/avsuite-go/ffmpeg/internal/bitio"
	"github.com/avsuite-go/ffmpeg/internal/celp"
)

const windowBlock = frameSize / 2 // The size of a block with pulses in a window.

// windowStarts contains the start of the first period for each code.
var windowStarts = [94]int16{
	-11, -9, -7, -5, -3, -1, 1, 3, 5, 7, 9, 11, 13, 15, 18, 17, 19, 20, 21, 22, 23, 24, 25, 26, 27, 28, 29, 30, 31, 32, 33, 35,
	37, 39, 41, 43, 45, 47, 49, 51, 53, 55, 57, 59, 61, 63, 65, 67, 69, 71, 73, 75, 77, 79, 81, 83, 85, 87, 89, 91, 93, 95, 97,
	99, 101, 103, 105, 107, 109, 111, 113, 115, 117, 119, 121, 123, 125, 127, 129, 131, 133, 135, 137, 139, 141, 143, 145, 147,
	149, 151, 153, 155, 157, 159,
}

// pulseWindow finds the positions of pulses that are near the start of each period.
type pulseWindow struct {
	isLong bool   // The code for the first period has 8 bits and not 6 bits.
	size   int    // The number of positions for the pulses after the start of a period.
	counts [2]int // The number of periods that start in each block. If it is less than 1, there is none.
	starts [2]int // The position of the first pulse in each block.
	next   int    // The position of the first period in the second block, after the pulse of the first block.
}

// read reads the position of the first period.
//
// Parameters:
//   - r: the data.
//   - lag0, lag1: the lags of the blocks.
func (w *pulseWindow) read(r *bitio.Reader, lag0, lag1 int) {
	const firstLong = 54
	code := int(r.Bits(6))
	if w.isLong = code >= firstLong; w.isLong {
		code += (code-firstLong)*3 + int(r.Bits(2))
	}
	start := int(windowStarts[code])
	w.size = 16
	if min(lag0, lag1) > 32 {
		w.size = 24
	}
	at := start
	for at < 0 {
		at += lag0
	}
	w.counts[0] = (lag0 - 1 + windowBlock - at) / lag0
	w.starts[0] = at - w.size/2
	at += w.counts[0] * lag0
	w.counts[1] = (lag1 - 1 + frameSize - at) / lag1
	w.starts[1] = at - (frameSize+w.size)/2

	// If the period starts before the block, a part of its window can be in the block.
	if start < windowBlock {
		for w.starts[1]-lag1+w.size > 0 {
			w.starts[1] -= lag1
		}
		if start < 0 {
			for w.starts[0]-lag0+w.size > 0 {
				w.starts[0] -= lag0
			}
		}
	}
}

// addPulses reads the pulses of a block. The result is false if there is no position for the last pulse.
//
// Parameters:
//   - pulses: the list of pulses.
//   - r: the data.
//   - block: the number of the block.
func (w *pulseWindow) addPulses(pulses *celp.Pulses, r *bitio.Reader, block int) bool {
	size := 12
	if w.isLong && block == 0 {
		size = 10
	}
	code := int(r.Bits(size))
	if w.counts[block] > 0 {
		w.addInside(pulses, code, w.starts[block])
	} else {
		addPair(pulses, code)
	}
	return w.addOutside(pulses, r, block)
}

// addInside adds three or four pulses in the window.
//
// Parameters:
//   - pulses: the list of pulses.
//   - code: the code of the pulses. The highest bit of each part is the sign.
//   - start: the start of the window.
func (w *pulseWindow) addInside(pulses *celp.Pulses, code, start int) {
	count, positionBits := 4, 2
	if w.size == 24 {
		count, positionBits = 3, 3
	}
	for i := count - 1; i >= 0; i-- {
		position := code&(1<<positionBits-1)*count + i + start
		for position < 0 {
			position += pulses.Lag
		}
		if position < windowBlock {
			addPulse(pulses, position, signOf(code>>positionBits&1))
		}
		code >>= positionBits + 1
	}
}

// signOf returns the sign of a pulse.
//
// Parameters:
//   - bit: the bit from the data.
func signOf(bit int) float32 {
	if bit != 0 {
		return -1
	}
	return 1
}

// addPair adds two pulses with a distance of 1, 3, 5 or 7 samples. They do not repeat.
//
// Parameters:
//   - pulses: the list of pulses. It is empty.
//   - code: the code of the pulses.
func addPair(pulses *celp.Pulses, code int) {
	position, distance := code>>1&255, 1
	for ; distance < 7 && position >= windowBlock-distance; distance += 2 {
		position -= windowBlock - distance
	}
	sign := signOf(code >> 9 & 1)
	addPulse(pulses, position, sign)
	addPulse(pulses, position+distance, sign*signOf(code&1))
	pulses.Single = 3
}

// addOutside adds one pulse at a position that is not in the window. The result is false if there is no such position.
//
// Parameters:
//   - pulses: the list of pulses.
//   - r: the data.
//   - block: the number of the block.
func (w *pulseWindow) addOutside(pulses *celp.Pulses, r *bitio.Reader, block int) bool {
	lag, hasPeriod := pulses.Lag, w.counts[block] > 0
	start := w.starts[block]
	for hasPeriod && start+w.size < 1 {
		start += lag
	}
	width, size := 16, 4
	if w.counts[0] > 0 {
		width, size = 32, 5
		if block == 1 {
			width, size = 8, 3
			if hasPeriod {
				start = w.next
			}
		}
	}
	var isUsed [windowBlock]bool
	search := 0
	if hasPeriod {
		search = start - width/2
		for ; start < windowBlock; start += lag {
			for i := max(start, 0); i < min(start+w.size, windowBlock); i++ {
				isUsed[i] = true
			}
		}
	}
	position := 0
	for left := int(r.Bits(size)); left >= 0; search++ {
		at := search
		for at < 0 {
			at += lag
		}
		if at >= windowBlock { // Continue with the first free position.
			for at = 0; isUsed[at]; {
				if at++; at == windowBlock {
					return false
				}
			}
		}
		if !isUsed[at] {
			isUsed[at] = true
			position = at
			left--
		}
	}
	addPulse(pulses, position, signOf(int(r.Bit())))
	w.next = 0
	if rest := (windowBlock - position) % lag; rest != 0 {
		w.next = lag - rest
	}
	return true
}
