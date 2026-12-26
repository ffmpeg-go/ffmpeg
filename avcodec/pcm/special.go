// PCM codecs
// Copyright (c) 2001 Fabrice Bellard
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

// Ported to Go from libavcodec/pcm.c and libavcodec/pcm_tablegen.h in FFmpeg 9.1.

package pcm

import (
	"math/bits"
	"sync"

	"github.com/avsuite-go/ffmpeg/avutil"
)

// law is a codec that keeps 16-bit samples as 8 bits on an approximately logarithmic scale.
type law struct {
	toLinear func(code byte) int // Converts one code to a 16-bit sample.
	mask     byte                // The code for the smallest positive sample.

	tables     sync.Once
	decodeInts [256]int16
	encodeInts [1 << 14]byte // The index is the sample as an unsigned number, without the two low bits.
}

var (
	alaw  = &law{toLinear: alawToLinear, mask: 0xD5}
	mulaw = &law{toLinear: mulawToLinear, mask: 0xFF}
	vidc  = &law{toLinear: vidcToLinear, mask: 0xFF}
)

// samples returns the functions that convert samples.
func (l *law) samples() samples { return samples{l.decode, l.encode} }

// decode converts codes to samples.
func (l *law) decode(dst, src []byte) {
	l.tables.Do(l.makeTables)
	out := avutil.View[int16](dst)
	for i, code := range src[:len(out)] {
		out[i] = l.decodeInts[code]
	}
}

// encode converts samples to codes.
func (l *law) encode(dst, src []byte) {
	l.tables.Do(l.makeTables)
	in := avutil.View[int16](src)
	dst = dst[:len(in)]
	for i, s := range in {
		dst[i] = l.encodeInts[(uint16(s)^0x8000)>>2]
	}
}

// makeTables fills the tables on the first use of the codec.
func (l *law) makeTables() {
	for code := range l.decodeInts {
		l.decodeInts[code] = int16(l.toLinear(byte(code)))
	}
	const middle = len(l.encodeInts) / 2
	negative := l.mask ^ 0x80 // The code for the smallest negative sample.
	l.encodeInts[middle] = l.mask
	next := 1
	for code := range byte(128) {
		// Each code is for the samples below the middle point between this code and the next code.
		limit := middle
		if code < 127 {
			limit = (l.toLinear(code^l.mask) + l.toLinear((code+1)^l.mask) + 4) >> 3
		}
		for ; next < limit; next++ {
			l.encodeInts[middle-next] = code ^ negative
			l.encodeInts[middle+next] = code ^ l.mask
		}
	}
	l.encodeInts[0] = l.encodeInts[1]
}

// The next functions are from g711.c by SUN microsystems (unrestricted use).

// lawBias is the constant that the mu-law and VIDC codes add to each sample.
const lawBias = 0x84

// alawToLinear converts an A-law code to a 16-bit sample.
func alawToLinear(code byte) int {
	code ^= 0x55
	t := int(code&0xF)*2 + 1
	if segment := code & 0x70 >> 4; segment != 0 {
		t = (t + 32) << (segment + 2)
	} else {
		t <<= 3
	}
	if code&0x80 != 0 {
		return t
	}
	return -t
}

// mulawToLinear converts a mu-law code to a 16-bit sample.
func mulawToLinear(code byte) int {
	code = ^code
	t := (int(code&0xF)<<3 + lawBias) << (code & 0x70 >> 4)
	if code&0x80 != 0 {
		return lawBias - t
	}
	return t - lawBias
}

// vidcToLinear converts an Acorn Archimedes VIDC code to a 16-bit sample.
func vidcToLinear(code byte) int {
	t := (int(code&0x1E>>1)<<3 + lawBias) << (code & 0xE0 >> 5)
	if code&1 != 0 {
		return lawBias - t
	}
	return t - lawBias
}

// decodeSGA converts samples that have a separate sign bit.
func decodeSGA(dst, src []byte) {
	for i, code := range src {
		if magnitude := code & 0x7F; code&0x80 != 0 {
			dst[i] = 128 - magnitude
		} else {
			dst[i] = 128 + magnitude
		}
	}
}

// decodeDaud converts D-Cinema samples. They have 24 bits, of which 16 contain the sample in the opposite
// bit order.
func decodeDaud(dst, src []byte) {
	out := avutil.View[uint16](dst)
	for i := range out {
		code := uint32(src[3*i])<<16 | uint32(src[3*i+1])<<8 | uint32(src[3*i+2])
		out[i] = bits.Reverse16(uint16(code >> 4))
	}
}

// encodeDaud makes D-Cinema samples.
func encodeDaud(dst, src []byte) {
	for i, s := range avutil.View[uint16](src) {
		code := uint32(bits.Reverse16(s)) << 4
		dst[3*i], dst[3*i+1], dst[3*i+2] = byte(code>>16), byte(code>>8), byte(code)
	}
}
