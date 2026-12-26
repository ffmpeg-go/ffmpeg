// Marking of references for the H.264 decoder
// Copyright (c) 2003 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libavcodec/h264_refs.c in FFmpeg 9.1.

package h264

import (
	"slices"

	"github.com/avsuite-go/ffmpeg/avutil"
)

// markReferences changes the buffer of the references after a picture that other pictures can use.
//
// Parameters:
//   - marks: the commands from the stream.
//   - explicit: the stream has commands. If not, the oldest picture leaves the buffer when the buffer is full.
func (d *decoder) markReferences(marks []mark, explicit bool) {
	b, current := &d.references, d.current
	if !explicit {
		marks = d.usualMarks()
	}
	correct, assigned := true, false
	for _, m := range marks {
		switch m.operation {
		case markRemoveShort, markShortToLong:
			correct = d.markShort(m) && correct
		case markRemoveLong:
			i, fields := splitNumber(m.long, d.structure)
			b.removeLong(i, fields^fullFrame)
		case markCurrentLong:
			d.markCurrentLong(m.long)
			assigned = true
		case markMostLong:
			for i := m.long; i < mostFrames; i++ {
				b.removeLong(i, 0)
			}
		case markReset:
			b.clear()
			d.order.frameNumber, current.frameNumber = 0, 0
			d.resetPending, current.reset = true, true
			d.delay.reset()
		}
	}
	if !assigned {
		correct = d.markCurrentShort() && correct
	}

	// A damaged stream can give too many references.
	if limit := max(d.sps.ReferenceFrames, 1); b.longCount+len(b.short) > limit {
		correct = false
		if len(b.short) > 0 {
			b.removeShort(b.short[len(b.short)-1].frameNumber, 0)
		} else {
			b.removeLong(slices.IndexFunc(b.long[:], func(p *picture) bool { return p != nil }), 0)
		}
	}
	for i := 0; i < len(b.short); i++ {
		p := b.short[i]
		age := (current.frameNumber - p.frameNumber) & (1<<d.sps.FrameNumberBits - 1)
		if p.gap && age > d.sps.ReferenceFrames {
			b.removeShort(p.frameNumber, 0)
		}
	}
	if correct {
		d.guessRecovery()
	}
}

// usualMarks returns the commands that remove the oldest picture from a full buffer.
func (d *decoder) usualMarks() []mark {
	b := &d.references
	secondField := d.structure != fullFrame && !d.firstField && d.current.used != 0
	if len(b.short) == 0 || b.longCount+len(b.short) < d.sps.ReferenceFrames || secondField {
		return nil
	}
	number := b.short[len(b.short)-1].frameNumber
	if d.structure == fullFrame {
		return []mark{{operation: markRemoveShort, number: number}}
	}
	return []mark{{operation: markRemoveShort, number: 2 * number}, {operation: markRemoveShort, number: 2*number + 1}}
}

// markShort removes a short reference or changes it to a long one. It returns false if the picture does not exist.
//
// Parameters:
//   - m: the command.
func (d *decoder) markShort(m mark) bool {
	b := &d.references
	number, fields := splitNumber(m.number, d.structure)
	i := b.findShort(number)
	if i < 0 {
		// The first field can be a long reference already.
		return m.operation == markShortToLong && b.long[m.long] != nil && b.long[m.long].frameNumber == number
	}
	if m.operation == markRemoveShort {
		return b.removeShort(number, fields^fullFrame)
	}
	p := b.short[i]
	if b.long[m.long] != p {
		b.removeLong(m.long, 0)
	}
	b.short = slices.Delete(b.short, i, i+1)
	b.setLong(m.long, p)
	return true
}

// markCurrentLong makes the current picture a long reference.
//
// Parameters:
//   - index: the index of the reference.
func (d *decoder) markCurrentLong(index int) {
	b, current := &d.references, d.current
	if len(b.short) > 0 && b.short[0] == current {
		b.short = slices.Delete(b.short, 0, 1)
	}
	if current.long {
		for i, p := range b.long {
			if p == current && i != index {
				b.removeLong(i, 0)
			}
		}
	}
	if b.long[index] != current {
		b.removeLong(index, 0)
		b.setLong(index, current)
	}
	current.used |= d.structure
}

// markCurrentShort makes the current picture a short reference. It returns false if the stream is damaged.
func (d *decoder) markCurrentShort() bool {
	b, current := &d.references, d.current
	if len(b.short) > 0 && b.short[0] == current {
		current.used |= d.structure // This is the second field.
		return true
	}
	if current.long {
		return false
	}
	duplicate := b.removeShort(current.frameNumber, 0)
	b.short = slices.Insert(b.short, 0, current)
	current.used |= d.structure
	return !duplicate
}

// guessRecovery finds pictures at which the decoder can start, although the stream does not mark them.
func (d *decoder) guessRecovery() {
	b := &d.references
	if b.longCount != 0 || d.current.frame.Picture != avutil.PictureI {
		return
	}
	var counts [2]int
	for _, pps := range d.sets.PPS {
		if pps != nil {
			counts[0], counts[1] = max(counts[0], pps.ReferenceCounts[0]), max(counts[1], pps.ReferenceCounts[1])
		}
	}
	field := boolInt(d.structure != fullFrame)
	few := len(b.short) <= 2 || counts[0] <= 2 && counts[1] <= 1 && d.delay.delay != 0 ||
		counts[0] <= 1+field && counts[1] <= 1
	if few && counts[0] <= 2+field+2*boolInt(!d.hasRecoveryPoint) {
		d.current.recovered |= recoveredGuess
		if d.delay.delay == 0 {
			d.recovered |= recoveredGuess
		}
	}
}
