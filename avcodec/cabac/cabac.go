// H.26L/H.264/AVC/JVT/14496-10/... encoder/decoder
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

// Ported to Go from libavcodec/cabac.c and cabac_functions.h in FFmpeg 9.1.

// Package cabac contains the binary arithmetic decoder of H.264 and HEVC.
package cabac

import (
	"encoding/binary"
	"math/bits"
)

// Decoder is the binary arithmetic decoder. It compares the highest nine bits of the value with the range. It keeps more bits
// than it needs, thus it does not read the data for each symbol.
type Decoder struct {
	value uint64
	spare int // The number of bits that the decoder does not use yet.
	width uint32
	data  []byte
	next  int // The position of the subsequent bytes.
}

// Open starts the decoder. It returns false if the data is not correct.
//
// Parameters:
//   - data: the data.
func (d *Decoder) Open(data []byte) bool {
	d.data, d.next, d.value, d.width = data, 0, 0, 0x1FE
	d.spare = -9
	d.refill()
	return uint64(d.width)<<uint(d.spare) >= d.value
}

// refill reads the subsequent bytes. The data continues with zeros after its end.
func (d *Decoder) refill() {
	if len(d.data)-d.next >= 4 {
		d.value = d.value<<32 | uint64(binary.BigEndian.Uint32(d.data[d.next:]))
	} else {
		for i := range 4 {
			d.value <<= 8
			if d.next+i < len(d.data) {
				d.value |= uint64(d.data[d.next+i])
			}
		}
	}
	d.next += 4
	d.spare += 32
}

// Position returns the number of bits that the decoder used.
func (d *Decoder) Position() int { return d.next*8 - d.spare }

// Skip starts the decoder again after bytes without arithmetic coding. It returns those bytes, and false if the data is not
// correct.
//
// Parameters:
//   - size: the number of bytes. They start at the subsequent complete byte.
func (d *Decoder) Skip(size int) (skipped []byte, ok bool) {
	start := (d.Position() + 7) >> 3
	if start+size > len(d.data) {
		return nil, false
	}
	skipped = d.data[start : start+size]
	return skipped, d.Open(d.data[start+size:])
}

// InitialState calculates the state of a context at the start of a slice.
//
// Parameters:
//   - slope, offset: the numbers from the specification.
//   - qp: the quantizer from 0 to 51.
func InitialState(slope, offset, qp int) uint8 {
	state := 2*(slope*qp>>4+offset) - 127
	state ^= state >> 63
	if state > 124 {
		state = 124 + state&1
	}
	return uint8(state)
}

// Symbol reads one binary symbol.
//
// Parameters:
//   - state: the state of the context.
func (d *Decoder) Symbol(state *uint8) int {
	s := *state
	low := uint32(lessProbableRange[(d.width&0xC0)<<1+uint32(s)&127])
	width := d.width - low
	scaled := uint64(width) << (uint(d.spare) & 63)
	// The mask has only ones for the less probable symbol.
	mask := int64(scaled-d.value-1) >> 63
	d.value -= scaled & uint64(mask)
	width += (low - width) & uint32(mask)
	s ^= uint8(mask)
	*state = nextState[s^0x80]
	shift := bits.LeadingZeros32(width) - 23
	d.width = width << (uint(shift) & 31)
	d.spare -= shift
	if d.spare < 0 {
		d.refill()
	}
	return int(s & 1)
}

// Direct reads one symbol that has the same probability for both values.
func (d *Decoder) Direct() int {
	d.spare--
	if d.spare < 0 {
		d.refill()
	}
	scaled := uint64(d.width) << (uint(d.spare) & 63)
	if d.value >= scaled {
		d.value -= scaled
		return 1
	}
	return 0
}

// Peek returns the subsequent symbols of [Decoder.Direct], but does not read them. The first symbol is the highest bit.
//
// Parameters:
//   - n: the number of symbols, from 1 to 16.
func (d *Decoder) Peek(n int) uint32 {
	if d.spare < n {
		d.refill()
	}
	// The symbols are the digits of the quotient of the value and the range.
	return uint32(d.value>>(uint(d.spare-n)&63)) / d.width
}

// Drop reads symbols that [Decoder.Peek] returned.
//
// Parameters:
//   - symbols: the symbols.
//   - n: the number of symbols.
func (d *Decoder) Drop(symbols uint32, n int) {
	d.spare -= n
	d.value -= uint64(symbols*d.width) << (uint(d.spare) & 63)
}

// Bits reads several symbols that have the same probability for both values. The first symbol is the highest bit.
//
// Parameters:
//   - n: the number of symbols, from 0 to 16.
func (d *Decoder) Bits(n int) (v uint32) {
	if n > 3 {
		v = d.Peek(n)
		d.Drop(v, n)
		return v
	}
	for range n {
		v = v<<1 | uint32(d.Direct())
	}
	return v
}

// Sign returns a value with the sign from the stream.
//
// Parameters:
//   - v: the value.
func (d *Decoder) Sign(v int32) int32 {
	negative := -int32(d.Direct())
	return v ^ negative - negative
}

// End reads the symbol that shows the end of the data.
func (d *Decoder) End() bool {
	d.width -= 2
	if d.value >= uint64(d.width)<<uint(d.spare) {
		return true
	}
	if d.width < 256 {
		d.width <<= 1
		d.spare--
		if d.spare < 0 {
			d.refill()
		}
	}
	return false
}
