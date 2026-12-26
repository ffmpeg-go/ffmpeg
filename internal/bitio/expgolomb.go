// Numbers in Exp-Golomb codes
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

// Ported to Go from libavcodec/golomb.h and libavcodec/leb.h in FFmpeg 9.1.

package bitio

import "math"

// UE reads an unsigned Exp-Golomb code. The result is the largest number if the code is too long. This is also the result
// after the end of the data.
func (r *Reader) UE() uint32 {
	zeros := r.Zeros(31)
	if zeros > 31 {
		return math.MaxUint32
	}
	return 1<<uint(zeros) - 1 + r.Bits(zeros)
}

// SE reads a signed Exp-Golomb code: 0, 1, -1, 2, -2 and so on.
func (r *Reader) SE() int32 { return -Unzigzag(r.UE()) }

// LEB128 reads a number that has 7 bits in each byte. The byte with the low bits is first, and the largest bit of a byte
// tells if more bytes follow. The number has 8 bytes at most.
func (r *Reader) LEB128() (number int64) {
	for shift := 0; shift < 56; shift += 7 {
		b := r.Bits(8)
		number |= int64(b&0x7F) << shift
		if b&0x80 == 0 {
			break
		}
	}
	return number
}

// InterleavedUE reads a number of Dirac or SVQ3. Before each bit of the number there is a zero bit. A one bit is after the last bit. The
// result is the largest number if the size is not correct.
func (r *Reader) InterleavedUE() uint32 {
	value := uint32(1)
	for !r.Flag() {
		if value >= 1<<31 || r.Left() <= 0 {
			return 1<<32 - 1
		}
		value = value<<1 | r.Bit()
	}
	return value - 1
}
