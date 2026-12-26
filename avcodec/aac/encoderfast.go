// Fast search for scale factors in the AAC encoder
// Copyright (C) 2008-2009 Konstantin Shishkov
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

// Ported to Go from libavcodec/aaccoder.c in FFmpeg 9.1.

package aac

import (
	"math"

	"github.com/avsuite-go/ffmpeg/internal/libm"
)

const (
	// lowestScale is the lowest scale factor that the searches use.
	lowestScale = 60

	// highestScale is the scale factor from which the fast search removes a band.
	highestScale = 218
)

// fastSearch finds the scale factors with few tests.
type fastSearch struct {
	*encoder
	c                            *codedChannel
	limits, distortions, largest bandTable[float32]
}

// searchFast selects the scale factors and the codebooks of a channel with the fast search.
//
// Parameters:
//   - c: the channel.
//   - channel: the number of the channel.
func (e *encoder) searchFast(c *codedChannel, channel int) {
	s := fastSearch{encoder: e, c: c}
	// With more than 5800 bits, the search possibly does not end.
	bits := int(min(float64(e.bitRate)*1024/float64(e.sampleRate)/float64(e.channels)*float64(e.lambda/neutralLambda), 5800))
	if !s.start(channel) {
		return
	}
	for i := range 10 {
		step := 1
		if i == 0 {
			step = 32
		}
		lowest := s.fit(bits, step)
		if !s.improve(min(max(lowest, lowestScale), maxScale-maxScaleStep)) {
			return
		}
	}
}

// start finds the empty bands and the first scale factors. The result is false if all bands are empty.
//
// Parameters:
//   - channel: the number of the channel.
func (s *fastSearch) start(channel int) bool {
	c, heard := s.c, &s.model.channels[channel].result
	lowest, hasData := float32(math.Inf(1)), false
	for index := range c.each {
		limit := float32(0)
		isEmpty := true
		for i := index; i < index+int(c.groups[c.window(index)])*bandStride; i += bandStride {
			a := &heard[i]
			limit += a.threshold
			if a.energy <= a.threshold || a.threshold == 0 {
				c.isEmpty[i] = true
			} else {
				isEmpty = false
			}
		}
		s.limits[index] = limit * 512
		c.kinds[index] = bandZero
		c.isEmpty[index] = isEmpty
		if !isEmpty {
			lowest = minimum(lowest, limit)
			hasData = true
		}
	}
	for index := range c.each {
		c.scales[index] = neutralScale
		if !c.isEmpty[index] {
			c.scales[index] = truncate(neutralScale + minimum(float32(libm.Log232(s.limits[index]/lowest)*4), 59))
		}
	}
	if !hasData {
		return false
	}
	s.prepare(c, &s.largest)
	return true
}

// prepare calculates the powers of the coefficients for the quantizer.
//
// Parameters:
//   - c: the channel.
//   - largest: gets the largest coefficient of each band to the power of 3/4.
func (e *encoder) prepare(c *codedChannel, largest *bandTable[float32]) {
	q := &e.quantizer
	toPowers.Best(q.powers[:], c.coefficients[:])
	q.reset()
	for index, b := range c.each {
		w := c.window(index)
		largest[index] = largestOf(q.powers[w*shortStride+int(c.starts[b]):], int(c.groups[w]), c.width(b))
	}
}

// groupCost returns the cost of a band for all windows of a group. The weight of the distortion is 1.
//
// Parameters:
//   - c: the channel.
//   - index, b: the index of the band in the tables, and the band.
//   - scale: the scale factor.
//   - kind: the codebook.
func (e *encoder) groupCost(c *codedChannel, index, b, scale int, kind bandType) (total bandCost) {
	w, q, width := c.window(index), &e.quantizer, c.width(b)
	for i := range int(c.groups[w]) {
		at := (w+i)*shortStride + int(c.starts[b])
		cost := q.cached(index+i*bandStride, c.coefficients[at:][:width], q.powers[at:], scale, kind)
		total.total += cost.total
		total.energy += cost.energy
		total.bits += cost.bits
	}
	return total
}

// fit changes all scale factors by the same value until the channel has a number of bits. The result is the smallest scale
// factor of all tests.
//
// Parameters:
//   - bits: the number of bits.
//   - step: the first change of the scale factors.
func (s *fastSearch) fit(bits, step int) int {
	c := s.c
	lowest := c.scales[0]
	for step != 0 {
		used, previous := 0, -1
		for index, b := range c.each {
			scale := c.scales[index]
			if c.isEmpty[index] || scale >= highestScale {
				continue
			}
			lowest = min(lowest, scale)
			cost := s.groupCost(c, index, b, scale, bookFor(s.largest[index], scale))
			s.distortions[index] = cost.total - float32(cost.bits)
			used += cost.bits
			if previous != -1 {
				used += int(scaleLengths[scale-previous+maxScaleStep])
			}
			previous = scale
		}
		isTooLarge := used > bits
		for i, scale := range c.scales {
			if isTooLarge && scale < highestScale-step {
				c.scales[i] += step
			} else if !isTooLarge && scale > lowestScale-step {
				c.scales[i] -= step
			}
		}
		step >>= 1
		if step == 0 && float64(used) > float64(bits)*1.02 && c.scales[0] < highestScale-1 {
			step = 1
		}
	}
	return lowest
}

// improve makes the scale factors smaller in bands with too much distortion, and selects the codebooks. The result is true if
// a scale factor changed.
//
// Parameters:
//   - lowest: the smallest scale factor of the channel.
func (s *fastSearch) improve(lowest int) (hasChanged bool) {
	c := s.c
	for index := range c.each {
		scale := c.scales[index]
		if s.distortions[index] > s.limits[index] && scale > lowestScale {
			// The encoder keeps some energy in each band.
			if bookFor(s.largest[index], scale-1) != bandZero {
				scale--
			} else {
				scale -= 2
			}
		}
		scale = min(max(scale, lowest), lowest+maxScaleStep, highestScale+1)
		hasChanged = hasChanged || scale != c.scales[index]
		c.scales[index] = scale
		c.kinds[index] = bookFor(s.largest[index], scale)
	}
	return hasChanged
}
