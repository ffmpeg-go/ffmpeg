// Copyright (c) 2003-2013 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libavcodec/rangecoder.c and libavcodec/ffv1.h in FFmpeg 9.1.

// Package rangecoder contains the adaptive arithmetic coder of FFV1, Snow and Dirac-like codecs. Each decision has a state, which is
// the probability of a one in units of 1/256. The coder changes the state after the decision.
package rangecoder

// States is the group of states for a number.
type States [32]uint8

// NewStates returns states for which zero and one have the same probability.
func NewStates() (s States) {
	s.Reset()
	return s
}

// Reset gives zero and one the same probability in all states.
func (s *States) Reset() {
	for i := range s {
		s[i] = Middle
	}
}

// Middle is the state for which zero and one have the same probability.
const Middle = 128

// Transitions has the state after a one for each state.
type Transitions [256]uint8

// Default is the table that most streams use.
var Default = NewTransitions(0.05, 256-8)

// NewTransitions calculates a table.
//
// Parameters:
//   - speed: the part of the difference between the probability and one that a decision removes.
//   - largest: the largest state.
func NewTransitions(speed float64, largest int64) (t Transitions) {
	const one = 1 << 32
	factor := int64(speed * one)
	next := func(p int64) int64 { return p + ((one-p)*factor+one/2)>>32 }
	round := func(p int64) int64 { return (256*p + one/2) >> 32 }

	last, p := int64(0), int64(one/2)
	for range 128 {
		state := max(round(p), last+1)
		if last != 0 && last < 256 && state <= largest {
			t[last] = uint8(state)
		}
		last, p = state, next(p)
	}
	// These are the states that the sequence from the middle does not have.
	for i := 256 - largest; i <= largest; i++ {
		if t[i] == 0 {
			t[i] = uint8(min(max(round(next((i*one+128)>>8)), i+1), largest))
		}
	}
	return t
}

// Decoder reads decisions.
type Decoder struct {
	low, size int32 // The position in the range and the size of the range.
	position  int
	extra     int // The number of bytes that the decoder used after the end of the data.
	data      []byte
	one, zero [256]uint8 // The next states.
}

// NewDecoder returns a decoder that has the default transitions.
//
// Parameters:
//   - data: the bytes.
func NewDecoder(data []byte) *Decoder {
	const largest = 0xff00
	d := &Decoder{size: largest, data: data, position: 2}
	var start [2]byte
	copy(start[:], data)
	if d.low = int32(start[0])<<8 | int32(start[1]); d.low >= largest {
		d.low, d.data = largest, data[:min(d.position, len(data))]
	}
	d.SetTransitions(&Default)
	return d
}

// SetTransitions changes the table for the next states. The states after a zero are symmetrical to those after a one.
//
// Parameters:
//   - t: the table.
func (d *Decoder) SetTransitions(t *Transitions) {
	d.one = *t
	for i := 1; i < len(t); i++ {
		d.zero[len(t)-i] = -t[i]
	}
}

// Data returns all bytes of the decoder. It does not return bytes that the decoder must not use.
func (d *Decoder) Data() []byte { return d.data }

// SetData changes the end of the data.
//
// Parameters:
//   - data: the bytes. The first one is the same as before.
func (d *Decoder) SetData(data []byte) { d.data = data }

// Position returns the number of bytes that the decoder used. It can be larger than the number of bytes in the data.
func (d *Decoder) Position() int { return d.position }

// IsAtEnd tells if the decoder used too many bytes after the end of the data.
func (d *Decoder) IsAtEnd() bool { return d.extra > 2 }

// refill reads the next byte.
func (d *Decoder) refill() {
	d.size <<= 8
	d.low <<= 8
	if d.position < len(d.data) {
		d.low += int32(d.data[d.position])
		d.position++
	} else {
		d.extra++
	}
}

// Bit reads a decision.
//
// Parameters:
//   - state: the state, which the function changes.
func (d *Decoder) Bit(state *uint8) bool {
	s := *state
	one := d.size * int32(s) >> 8
	d.size -= one
	isOne := d.low >= d.size
	if isOne {
		d.low -= d.size
		d.size = one
		*state = d.one[s]
	} else {
		*state = d.zero[s]
	}
	if d.size < 0x100 {
		d.refill()
	}
	return isOne
}

// Invalid is the result of [Decoder.Number] for a number that is too large. Some decoders ignore this error and use the value.
const Invalid = -1094995529

// Number reads a number.
//
// Parameters:
//   - s: the states.
//   - signed: true if the number has a sign.
func (d *Decoder) Number(s *States, signed bool) int32 {
	// These are the first states for each part of a number. Large numbers use the last state of a part for many bits.
	const lengths, signs, digits = 1, 11, 22
	if d.Bit(&s[0]) {
		return 0
	}
	length := 0 // The number of bits after the highest one.
	for d.Bit(&s[lengths+min(length, 9)]) {
		if length++; length > 31 {
			return Invalid
		}
	}
	v := uint32(1)
	for i := length - 1; i >= 0; i-- {
		v <<= 1
		if d.Bit(&s[digits+min(i, 9)]) {
			v++
		}
	}
	if signed && d.Bit(&s[signs+min(length, 10)]) {
		return -int32(v)
	}
	return int32(v)
}
