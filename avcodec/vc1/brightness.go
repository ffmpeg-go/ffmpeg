// Compensation of the brightness for VC-1
// Copyright (c) 2011 Mashiat Sarker Shakkhar
// Copyright (c) 2006-2007 Konstantin Shishkov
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

// Ported to Go from libavcodec/vc1.c in FFmpeg 9.1.

package vc1

import "github.com/avsuite-go/ffmpeg/internal/bitio"

// change is a linear change of the brightness of a reference picture.
type change struct{ scale, shift int }

// noChange keeps the values.
var noChange = change{scale: 32}

// readChange reads a [change].
//
// Parameters:
//   - r: the header of a picture.
func readChange(r *bitio.Reader) change {
	scale := int(r.Bits(6))
	return change{scale, int(r.Bits(6))}
}

// factors returns the factor and the offset for luma samples in units of 1/64.
func (c change) factors() (factor, offset int) {
	const highShifts, unit = 32, 64
	if c.scale == 0 {
		// The values are negative.
		factor, offset = -unit, (255-c.shift*2)*unit
		if c.shift >= highShifts {
			offset += 128 * unit
		}
		return factor, offset
	}
	shift := c.shift
	if shift >= highShifts {
		shift -= 64
	}
	return c.scale + 32, shift * unit
}

// compensation has the changes of the brightness for the two fields of a reference picture.
type compensation struct {
	isActive     bool
	luma, chroma [2][256]uint8 // The new value for each value. The index is 1 for the bottom field.
}

// reset removes all changes.
func (c *compensation) reset() {
	c.isActive = false
	for field := range 2 {
		for i := range 256 {
			c.luma[field][i], c.chroma[field][i] = uint8(i), uint8(i)
		}
	}
}

// add applies a change after the changes from before.
//
// Parameters:
//   - field: the index of the field.
//   - change: the change.
func (c *compensation) add(field int, change change) {
	const center = 128
	c.isActive = true
	factor, offset := change.factors()
	luma, chroma := &c.luma[field], &c.chroma[field]
	for i := range 256 {
		luma[i] = uint8(max(0, min(255, (factor*int(luma[i])+offset+32)>>6)))
		chroma[i] = uint8(max(0, min(255, (factor*(int(chroma[i])-center)+center*64+32)>>6)))
	}
}

// set is [compensation.add], but it replaces the changes from before.
//
// Parameters: refer to add.
func (c *compensation) set(field int, change change) {
	for i := range 256 {
		c.luma[field][i], c.chroma[field][i] = uint8(i), uint8(i)
	}
	c.add(field, change)
}

// brightness has the compensations for all pictures that a decoder keeps.
type brightness struct {
	last, following, other *compensation
	current                *compensation // The one for the present picture, if it is a reference later.
}

// newBrightness returns the start values. As in FFmpeg, the tables are zero until there is a reference picture. This has an effect
// only on a stream that starts without a key picture.
func newBrightness() brightness {
	b := brightness{last: new(compensation), following: new(compensation), other: new(compensation)}
	b.current = b.other
	return b
}

// next prepares the compensations for a new picture.
//
// Parameters:
//   - isBackward: true for a B-picture, which cannot be a reference.
func (b *brightness) next(isBackward bool) {
	if isBackward {
		b.current = b.other
	} else {
		b.last, b.following = b.following, b.last
		b.current = b.following
	}
	b.current.reset()
}
