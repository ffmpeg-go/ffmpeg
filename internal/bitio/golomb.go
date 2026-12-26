// Exp golomb vlc stuff
// Copyright (c) 2003 Michael Niedermayer <michaelni@gmx.at>
// Copyright (c) 2004 Alex Beregszaszi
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

// Ported to Go from libavcodec/golomb.h in FFmpeg 9.1.

package bitio

import (
	"encoding/binary"
	"math"
	"math/bits"
)

// NoGolomb is the result of [Reader.Golomb] for a code that is too long.
const NoGolomb = math.MaxUint32

// Golomb reads an unsigned Golomb-Rice code: a number of zeros, a one, and k more bits.
//
// Parameters:
//   - k: the number of bits after the first part, from 0 to 31.
//   - limit: a code with limit-1 zeros has a number of the size escape, and a code with more zeros is not permitted.
//   - escape: the size of the number in such a code, or zero if it is not permitted.
func (r *Reader) Golomb(k, limit, escape int) uint32 {
	start := r.pos
	zeros := r.Zeros(limit)
	switch {
	case zeros < limit-1:
		return r.Bits(k) + uint32(zeros)<<uint(k)
	case zeros == limit-1 && escape > 0:
		return r.Bits(escape) + 1
	}
	r.pos = start + limit + 1 // JPEG-LS continues after a code that is not permitted.
	return NoGolomb
}

// Unzigzag changes the unsigned number in a code to a signed number: 0, -1, 1, -2, 2 and so on.
//
// Parameters:
//   - v: the unsigned number.
func Unzigzag(v uint32) int32 { return int32(v>>1) ^ -int32(v&1) }

// Zigzag is the opposite of [Unzigzag].
//
// Parameters:
//   - v: the signed number.
func Zigzag(v int32) uint32 { return uint32(v)<<1 ^ uint32(v>>31) }

// SignedGolombs reads Golomb-Rice codes of signed numbers. The result is false if one of them is not permitted.
//
// Parameters:
//   - dst: the function fills it.
//   - k, limit, escape: refer to [Reader.Golomb].
func (r *Reader) SignedGolombs(dst []int32, k, limit, escape int) bool {
	position, shift := r.pos, uint(63-k)
	for i := range dst {
		// Most codes are short, thus one read of the memory is sufficient.
		if at := position >> 3; at+8 <= len(r.data) {
			window := binary.BigEndian.Uint64(r.data[at:]) << (position & 7)
			zeros := bits.LeadingZeros64(window)
			if length := zeros + 1 + k; length <= 57 && zeros < limit-1 {
				// The one before the last k bits increases the number of zeros by one.
				v := uint32(window<<(zeros&63)>>(shift&63)) + uint32(zeros-1)<<(k&31)
				dst[i] = Unzigzag(v)
				position += length
				continue
			}
		}
		r.pos = position
		v := r.Golomb(k, limit, escape)
		if v == NoGolomb {
			return false
		}
		dst[i], position = Unzigzag(v), r.pos
	}
	r.pos = position
	return true
}

// Golomb writes an unsigned Golomb-Rice code that has no limit.
//
// Parameters:
//   - v: the number.
//   - k: the number of bits after the first part, from 0 to 31.
func (w *Writer) Golomb(v uint32, k int) {
	zeros := int(v >> uint(k))
	for ; zeros > 31; zeros -= 32 {
		w.Bits(32, 0)
	}
	if zeros+1+k <= 32 {
		w.Bits(zeros+1+k, 1<<uint(k)|v&(1<<uint(k)-1))
		return
	}
	w.Bits(zeros+1, 1)
	w.Bits(k, v)
}

// interleavedStep is a part of an interleaved code: 4 pairs of bits, or fewer if the code ends in this part. A pair is a zero
// and one bit of the number. A one ends the code.
type interleavedStep struct {
	length uint8 // The number of bits, which is odd if the code ends.
	count  uint8 // The number of bits of the number.
	value  uint8 // The bits of the number.
}

// interleavedSteps has the part for each value of the next 8 bits.
var interleavedSteps = func() (steps [256]interleavedStep) {
	for i := range steps {
		s := &steps[i]
		for s.length < 8 {
			next := i << s.length
			s.length++
			if next&0x80 != 0 {
				break
			}
			s.length++
			s.count++
			s.value = s.value<<1 | uint8(next>>6&1)
		}
	}
	return steps
}()

// Interleaved reads an unsigned Exp-Golomb code in which the bits of the number alternate with the zeros of the length.
func (r *Reader) Interleaved() uint32 {
	const (
		largest = 1 << 27 // A number of this size has no space for one more part.
		extra   = 8       // The reader of FFmpeg stops this number of bits after the end of the data.
	)
	v := uint32(1)
	for {
		s := &interleavedSteps[r.Peek(8)]
		r.pos += int(s.length)
		v = v<<s.count | uint32(s.value)
		if s.length&1 != 0 || v >= largest || r.Left() <= -extra {
			return v - 1
		}
	}
}

// SignedInterleaved is [Reader.Interleaved] for the signed numbers 0, 1, -1, 2, -2 and so on. The result is false, and
// the position does not change, if the code has more than 32 bits.
func (r *Reader) SignedInterleaved() (v int, ok bool) {
	const ends = 0xaaaaaaaa // The bits that can end the code.
	if r.Peek(32)&ends == 0 {
		return 0, false
	}
	return -int(Unzigzag(r.Interleaved())), true
}
