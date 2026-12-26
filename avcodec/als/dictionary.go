// Masked Lempel-Ziv decoder
// Copyright (c) 2016 Umair Khan <omerjerk@gmail.com>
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

// Ported to Go from libavcodec/mlz.c in FFmpeg 9.1.

package als

import (
	"github.com/avsuite-go/ffmpeg/internal/audiodec"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// These are the codes that do not give bytes.
const (
	flushCode  = 256 // The dictionary becomes empty.
	freezeCode = 257 // The dictionary does not change after this code.
	firstCode  = 258 // The first code that is a string in the dictionary.
	lastCode   = 1<<15 - 1

	leastCodeBits  = 9
	dictionarySize = 35023
)

// entry is a string in the dictionary: a shorter string and one byte.
type entry struct {
	parent int32
	size   int32 // The number of bytes in the string.
	last   byte
}

// dictionary is a decoder for the masked Lempel-Ziv codes, which compress the bits that are not in the integer samples.
type dictionary struct {
	entries  [dictionarySize]entry
	next     int // The code of the next string.
	codeBits int
	isFrozen bool
}

// flush removes all strings.
func (d *dictionary) flush() { d.next, d.codeBits, d.isFrozen = firstCode, leastCodeBits, false }

// write writes the string of a code. It returns the number of bytes and the first byte. If there is not sufficient space, it
// writes nothing and returns zero and 0xFF.
//
// Parameters:
//   - dst: the function writes the string to its start.
//   - code: the code of a byte or of a string in the dictionary.
func (d *dictionary) write(dst []byte, code int) (size int, first byte) {
	size = 1
	if code >= firstCode {
		size = int(d.entries[code].size)
	}
	if size > len(dst) {
		return 0, 0xFF
	}
	for i := size - 1; i > 0; i-- {
		dst[i] = d.entries[code].last
		code = int(d.entries[code].parent)
	}
	dst[0] = byte(code)
	return size, dst[0]
}

// add adds a string to the dictionary.
//
// Parameters:
//   - parent: the code of the string without its last byte.
//   - last: the last byte.
func (d *dictionary) add(parent int, last byte) error {
	size := int32(2)
	if parent >= firstCode {
		size = d.entries[parent].size + 1
	}
	d.entries[d.next] = entry{parent: int32(parent), size: size, last: last}
	if d.next >= dictionarySize-1 {
		return audiodec.ErrPacket
	}
	d.next++
	return nil
}

// read reads bytes.
//
// Parameters:
//   - r: the packet.
//   - dst: the function fills it.
func (d *dictionary) read(r *bitio.Reader, dst []byte) error {
	for last := -1; len(dst) > 0; {
		code := 0
		for i := range d.codeBits {
			code |= int(r.Bit()) << i
		}
		switch most := 1 << d.codeBits; {
		case code == flushCode || code == lastCode:
			d.flush()
			last = -1
			continue
		case code == freezeCode:
			d.isFrozen = true
			continue
		case code == most-1:
			d.codeBits++
			continue
		}
		isNew, text := code >= d.next, code
		if isNew {
			// The string is the last string and its first byte.
			if text = last; code > d.next || last < 0 {
				return audiodec.ErrPacket
			}
		}
		size, first := d.write(dst, text)
		if dst = dst[size:]; isNew && size > 0 {
			size, first = d.write(dst, int(first))
			dst = dst[size:]
		}
		if d.isFrozen && !isNew {
			continue
		}
		if last >= 0 {
			if err := d.add(last, first); err != nil {
				return err
			}
		}
		last = code
	}
	return nil
}
