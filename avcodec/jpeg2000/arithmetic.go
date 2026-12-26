// The arithmetic decoder of JPEG 2000
// Copyright (c) 2007 Kamil Nowosad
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

// Ported to Go from libavcodec/mqc.c and libavcodec/mqcdec.c in FFmpeg 9.1.

package jpeg2000

// A codingState is an estimate of the probability of a bit.
type codingState struct {
	interval   uint32 // The size of the interval for the less probable value.
	usual      uint32 // The more probable value.
	next       uint8  // The next state after the more probable value.
	nextUnlike uint8  // The next state after the less probable value.
}

// The contexts for special bits. The other ones are for the significance (0 to 8), the sign (9 to 13) and the refinement
// (14 to 16) of a coefficient.
const (
	contextUniform = 17
	contextRun     = 18
	contexts       = 19
)

// These tables have one entry for each two states. The two states have a different more probable value.
var (
	intervals = [47]uint16{
		0x5601, 0x3401, 0x1801, 0x0AC1, 0x0521, 0x0221, 0x5601, 0x5401, 0x4801, 0x3801, 0x3001, 0x2401,
		0x1C01, 0x1601, 0x5601, 0x5401, 0x5101, 0x4801, 0x3801, 0x3401, 0x3001, 0x2801, 0x2401, 0x2201,
		0x1C01, 0x1801, 0x1601, 0x1401, 0x1201, 0x1101, 0x0AC1, 0x09C1, 0x08A1, 0x0521, 0x0441, 0x02A1,
		0x0221, 0x0141, 0x0111, 0x0085, 0x0049, 0x0025, 0x0015, 0x0009, 0x0005, 0x0001, 0x5601,
	}
	afterUsual = [47]uint8{
		1, 2, 3, 4, 5, 38, 7, 8, 9, 10, 11, 12, 13, 29, 15, 16, 17, 18, 19, 20, 21, 22, 23, 24, 25, 26, 27, 28, 29, 30, 31,
		32, 33, 34, 35, 36, 37, 38, 39, 40, 41, 42, 43, 44, 45, 45, 46,
	}
	afterUnlike = [47]uint8{
		1, 6, 9, 12, 29, 33, 6, 14, 14, 14, 17, 18, 20, 21, 14, 14, 15, 16, 17, 18, 19, 19, 20, 21, 22, 23, 24, 25, 26, 27,
		28, 29, 30, 31, 32, 33, 34, 35, 36, 37, 38, 39, 40, 41, 42, 43, 46,
	}
	// codingStates has a size that is a power of two, thus an index with eight bits needs no examination.
	codingStates = makeCodingStates()
)

// makeCodingStates makes the table of states.
func makeCodingStates() (table [256]codingState) {
	for i := range 2 * len(intervals) {
		pair, usual := i/2, uint8(i&1)
		s := codingState{interval: uint32(intervals[pair]), usual: uint32(usual)}
		s.next = 2*afterUsual[pair] + usual
		s.nextUnlike = 2*afterUnlike[pair] + usual
		if pair == 0 || pair == 6 || pair == 14 { // These states also change the more probable value.
			s.nextUnlike ^= 1
		}
		table[i] = s
	}
	return table
}

// An arithmeticDecoder is the MQ decoder. It also reads the parts of a code block that have no arithmetic code.
type arithmeticDecoder struct {
	data   []byte
	at     int // The index of the last byte in code.
	size   uint32
	code   uint32 // The inverse code. The lowest bit that is one is after the last bit from the data.
	states [contexts]uint8
}

// resetStates gives all contexts their initial state.
func (a *arithmeticDecoder) resetStates() {
	a.states = [contexts]uint8{0: 2 * 4, contextUniform: 2 * 46, contextRun: 2 * 3}
}

// peek returns a byte of the data. After the end of the data, all bits are one.
//
// Parameters:
//   - i: the index of the byte.
func (a *arithmeticDecoder) peek(i int) uint32 {
	if uint(i) < uint(len(a.data)) {
		return uint32(a.data[i])
	}
	return 0xFF
}

// start starts to read a segment.
//
// Parameters:
//   - at: the index of the first byte.
func (a *arithmeticDecoder) start(at int) {
	a.at = at
	a.code = (a.peek(at) ^ 0xFF) << 16
	a.load()
	a.code <<= 7
	a.size = 0x8000
}

// load adds a byte to the code. After a byte with the value 0xFF, the next byte has only seven bits. If the next byte is
// then more than 0x8F, it is a marker and the segment is complete.
func (a *arithmeticDecoder) load() {
	next := a.peek(a.at + 1)
	switch {
	case a.peek(a.at) != 0xFF:
		a.at++
		a.code += 1 + 0xFF00 - next<<8
	case next > 0x8F:
		a.code++
	default:
		a.at++
		a.code += 2 + 0xFE00 - next<<9
	}
}

// decode reads a bit.
//
// Parameters:
//   - context: the context.
func (a *arithmeticDecoder) decode(context uint8) uint32 {
	state := &a.states[context]
	s := &codingStates[*state]
	if a.size -= s.interval; a.code>>16 < a.size && a.size&0x8000 != 0 {
		return s.usual
	}
	return a.adapt(state, s)
}

// adapt completes decode if the interval becomes too small.
//
// Parameters:
//   - state: the state to change.
//   - s: the values of this state.
func (a *arithmeticDecoder) adapt(state *uint8, s *codingState) uint32 {
	isSmall, isUpper := a.size < s.interval, a.code>>16 >= a.size
	if isUpper {
		a.code -= a.size << 16
		a.size = s.interval
	}
	bit := s.usual
	if isSmall == isUpper {
		*state = s.next
	} else {
		bit ^= 1
		*state = s.nextUnlike
	}
	for {
		if a.code&0xFF == 0 {
			a.code -= 0x100
			a.load()
		}
		a.size <<= 1
		a.code <<= 1
		if a.size&0x8000 != 0 {
			return bit
		}
	}
}

// raw reads a bit that has no arithmetic code.
func (a *arithmeticDecoder) raw() uint32 {
	bit := ^a.code >> 30 & 1
	if a.code&0xFF == 0 {
		a.code -= 0x100
		a.load()
	}
	a.code <<= 1
	return bit
}
