// Order of the pictures in H.264 streams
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

// Ported to Go from libavcodec/h264_parse.c in FFmpeg 9.1.

package h264

import "math"

// structure tells which fields a picture contains.
type structure uint8

const (
	topField    structure = 1
	bottomField structure = 2
	fullFrame   structure = topField | bottomField
)

// order calculates the position of a picture in the output order (POC).
type order struct {
	// These fields come from the header of a slice.
	frameNumber int
	low         int // The low bits of the position.
	bottomDelta int
	deltas      [2]int

	high         int // The other bits of the position.
	numberOffset int

	// These are the values of the previous reference picture. The value previousLow is -1 if it is not known.
	previousHigh, previousLow, previousNumber, previousOffset int
}

// unknownPosition is the position of a field that the picture does not have.
const unknownPosition = math.MaxInt32

// calculate returns the positions of the two fields. The result is false if they are too large.
//
// Parameters:
//   - s: the sequence parameter set.
//   - picture: the fields of the picture.
//   - reference: true if other pictures use the picture.
func (o *order) calculate(s *SPS, picture structure, reference bool) (fields [2]int, correct bool) {
	o.numberOffset = o.previousOffset
	if o.frameNumber < o.previousNumber {
		o.numberOffset += 1 << s.FrameNumberBits
	}
	number := o.numberOffset + o.frameNumber
	switch s.OrderType {
	case 0:
		size := 1 << s.OrderBits
		if o.previousLow < 0 {
			o.previousLow = o.low
		}
		o.high = o.previousHigh
		if difference := o.low - o.previousLow; difference <= -size/2 {
			o.high += size
		} else if difference > size/2 {
			o.high -= size
		}
		fields = [2]int{o.high + o.low, o.high + o.low}
		if picture == fullFrame {
			fields[1] += o.bottomDelta
		}
	case 1:
		fields[0] = o.expected(s, number, reference) + o.deltas[0]
		fields[1] = fields[0] + int(s.OffsetForBottom)
		if picture == fullFrame {
			fields[1] += o.deltas[1]
		}
	default:
		position := 2 * number
		if !reference {
			position--
		}
		fields = [2]int{position, position}
	}
	correct = fields[0] == int(int32(fields[0])) && fields[1] == int(int32(fields[1]))
	if picture == bottomField {
		fields[0] = unknownPosition
	}
	if picture == topField {
		fields[1] = unknownPosition
	}
	return fields, correct
}

// expected returns the position of a picture for the order type 1, in which the positions repeat with a period.
//
// Parameters:
//   - s: the sequence parameter set.
//   - number: the number of the frame.
//   - reference: true if other pictures use the picture.
func (o *order) expected(s *SPS, number int, reference bool) (position int) {
	offsets := s.OffsetsForReference
	if !reference {
		position = int(s.OffsetForNonReference)
		number--
	}
	if len(offsets) == 0 || number <= 0 {
		return position
	}
	sum := 0
	for _, offset := range offsets {
		sum += int(offset)
	}
	cycles, last := (number-1)/len(offsets), (number-1)%len(offsets)
	position += cycles * sum
	for _, offset := range offsets[:last+1] {
		position += int(offset)
	}
	return position
}

// finish stores the values for the next picture.
//
// Parameters:
//   - reference: true if other pictures use the picture.
//   - reset: true if the picture starts the order again.
//   - top: the position of the top field, or zero if the picture does not have it.
func (o *order) finish(reference, reset bool, top int) {
	if reset {
		o.previousNumber, o.previousOffset, o.previousHigh, o.previousLow = 0, 0, 0, top
		return
	}
	o.previousNumber, o.previousOffset = o.frameNumber, o.numberOffset
	if reference {
		o.previousHigh, o.previousLow = o.high, o.low
	}
}

// start prepares for a picture that starts a new sequence.
func (o *order) start() {
	o.previousNumber, o.previousOffset, o.previousHigh, o.previousLow = 0, 0, 0, 0
}

// delayFinder finds the number of frames that a decoder must keep to put the frames in the correct order.
type delayFinder struct {
	last  [mostFrames]int // The largest positions in the output order, in increasing order.
	delay int
}

// newDelayFinder returns the state at the start of a stream.
func newDelayFinder() (d delayFinder) {
	d.reset()
	return d
}

// reset removes all positions.
func (d *delayFinder) reset() {
	for i := range d.last {
		d.last[i] = math.MinInt32
	}
}

// add uses the position of a frame.
//
// Parameters:
//   - s: the sequence parameter set.
//   - position: the position of the frame in the output order.
//   - bidirectional: true if the frame is a B-frame.
//
// The result is true if the position is before all others. Then the output order starts again.
func (d *delayFinder) add(s *SPS, position int, bidirectional bool) bool {
	if s.HasRestrictions {
		d.delay = max(d.delay, s.ReorderFrames)
	}
	later := len(d.last) // The number of frames with a larger position.
	for i, last := range d.last {
		if position < last {
			break
		}
		if i > 0 {
			d.last[i-1] = last
		}
		later--
	}
	if i := len(d.last) - later; i > 0 {
		d.last[i-1] = position
	}
	const end = mostFrames - 1
	if bidirectional || d.last[end-1] > math.MinInt32 && d.last[end]-d.last[end-1] > 2 {
		later = max(later, 1)
	}
	if later == mostFrames {
		d.reset()
		d.last[0] = position
		return true
	}
	if !s.HasRestrictions {
		d.delay = max(d.delay, later)
	}
	return false
}
