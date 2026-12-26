// Bit allocation in the AC-3 and E-AC-3 encoders
// Copyright (c) 2000 Fabrice Bellard
// Copyright (c) 2006-2011 Justin Ruggles <justin.ruggles@gmail.com>
// Copyright (c) 2006-2010 Prakash Punnoor <prakash@punnoor.de>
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

// Ported to Go from libavcodec/ac3enc.c and libavcodec/ac3dsp.c in FFmpeg 9.1.

package ac3

// These are the codes for the parameters of the mask. They do not change.
const (
	slowDecayCode    = 2
	fastDecayCode    = 1
	slowGainCode     = 1
	floorCode        = 7
	fastGainCode     = 4
	decibelsCode     = 3
	decibelsEnhanced = 2 // The value for E-AC-3.
)

// setMasking sets the parameters of the mask.
func (e *encoder) setMasking() {
	e.masking = allocation{
		rateCode:       e.rateCode,
		slowDecay:      int(slowDecays[slowDecayCode]),
		fastDecay:      int(fastDecays[fastDecayCode]),
		slowGain:       int(slowGains[slowGainCode]),
		decibelsPerBit: int(decibelsPerBit[decibelsCode]),
		floor:          int(floors[floorCode]),
	}
	if e.isEnhanced {
		e.masking.decibelsPerBit = int(decibelsPerBit[decibelsEnhanced])
	}
	e.offset = 40 << 4
}

// allocate finds the largest offset for which the mantissas are not too large for the frame.
//
// Parameters:
//   - left: the number of bits for the mantissas.
func (e *encoder) allocate(left int) error {
	if left < 0 {
		return errTooSmall
	}
	if err := e.calculateMasks(); err != nil {
		return err
	}
	const largest = 1023
	if e.offset == largest && e.try(largest) <= left {
		e.best ^= 1
		return nil // The last frame also had the best quality.
	}
	e.offset &^= 15
	for e.try(e.offset) > left {
		if e.offset -= 64; e.offset < 0 {
			return errTooSmall
		}
	}
	e.best ^= 1
	for step := 64; step > 0; step >>= 2 {
		for e.offset+step <= largest && e.try(e.offset+step) <= left {
			e.offset += step
			e.best ^= 1
		}
	}
	return nil
}

// calculateMasks calculates the mask of each channel.
func (e *encoder) calculateMasks() error {
	noDeltas := deltas{mode: deltaNone}
	for i := e.firstChannel(); i <= e.count; i++ {
		c := &e.channels[i]
		for block := range e.blockCount {
			if c.strategies[block] == reuse {
				continue
			}
			l := &c.levels[block]
			l.calculate(&c.exponents[block], c.start, c.end)
			if err := e.masking.mask(&c.masks[block], &l.bands, c.start, c.end, int(fastGains[fastGainCode]), i > e.full, &noDeltas); err != nil {
				return err
			}
		}
	}
	return nil
}

// try calculates the pointers for an offset. The result is the number of bits for the mantissas. The pointers do not replace
// the best ones.
//
// Parameters:
//   - offset: the ratio of the signal to the noise, from 0 to 1023. A larger value gives more bits.
func (e *encoder) try(offset int) int {
	var counts [maxBlocks][16]int
	for i := e.firstChannel(); i <= e.count; i++ {
		c := &e.channels[i]
		for block := 0; block < e.blockCount; {
			p := &c.pointers[e.best^1][block]
			point(p, &c.masks[block], &c.levels[block].bins, c.start, c.end, (offset-240)*4, e.masking.floor, &pointers)
			var n [16]int
			for _, v := range p[c.start:c.end] {
				n[v&15]++
			}
			for origin := c.origins[block]; block < e.blockCount && c.origins[block] == origin; block++ {
				for j, v := range n {
					counts[block][j] += v
				}
			}
		}
	}
	sum := 0
	for block := range e.blockCount {
		for j, n := range counts[block] {
			// The last group of mantissas in a block can have fewer mantissas.
			q := &quantizers[j]
			sum += (n + int(q.size) - 1) / int(q.size) * int(q.bits)
		}
	}
	return sum
}

// inGroup is the marker for a mantissa that is in the number of an earlier mantissa.
const inGroup = 0x8000

// quantize calculates the mantissas of a block.
//
// Parameters:
//   - block: the block.
func (e *encoder) quantize(block int) {
	var groups [5]struct {
		first *uint16 // The number of the group.
		next  uint8   // The factor of the next mantissa. It is zero if the group is complete.
	}
	for _, i := range e.sequence {
		c, mantissas := &e.channels[i], &e.mantissas[i]
		origin := c.origins[block]
		coefficients, exponents, pointers := &c.coefficients[block], &c.exponents[origin], &c.pointers[e.best][origin]
		for j := c.start; j < c.end; j++ {
			pointer := pointers[j] & 15
			if pointer == 0 {
				continue
			}
			v, exponent, q := coefficients[j], exponents[j], &quantizers[pointer]
			if q.levels == 0 {
				v = (v<<exponent>>(24-q.bits) + 1) >> 1
				mantissas[j] = uint16(min(v, 1<<(q.bits-1)-1))
				continue
			}
			// The limits are necessary only if the samples are much too loud. FFmpeg then damages the numbers before this one.
			v = min(max((v*q.levels>>(24-exponent)+q.levels)>>1, 0), q.levels-1)
			if q.size == 1 {
				mantissas[j] = uint16(v)
				continue
			}
			group := &groups[pointer]
			if group.next == 0 {
				group.first, group.next = &mantissas[j], q.factor
				mantissas[j] = 0
			} else {
				mantissas[j] = inGroup
			}
			*group.first += uint16(v) * uint16(group.next)
			group.next /= uint8(q.levels)
		}
	}
}
