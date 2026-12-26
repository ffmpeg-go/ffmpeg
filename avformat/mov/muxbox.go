// Boxes of MP4 files for the output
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

// Ported to Go from libavformat/movenc.c in FFmpeg 9.1.

package mov

import (
	"encoding/binary"
	"unicode/utf8"
)

// boxes is a buffer with boxes. Apple calls them atoms. Each method adds data at its end. All numbers are big-endian.
type boxes []byte

// byte adds one byte.
//
// Parameters:
//   - v: the value.
func (b *boxes) byte(v byte) { *b = append(*b, v) }

// u16 adds a number with 16 bits.
//
// Parameters:
//   - v: the value.
func (b *boxes) u16(v uint16) { *b = binary.BigEndian.AppendUint16(*b, v) }

// u32 adds a number with 32 bits.
//
// Parameters:
//   - v: the value.
func (b *boxes) u32(v uint32) { *b = binary.BigEndian.AppendUint32(*b, v) }

// u64 adds a number with 64 bits.
//
// Parameters:
//   - v: the value.
func (b *boxes) u64(v uint64) { *b = binary.BigEndian.AppendUint64(*b, v) }

// numbers adds numbers with 32 bits.
//
// Parameters:
//   - values: the values.
func (b *boxes) numbers(values ...uint32) {
	for _, v := range values {
		b.u32(v)
	}
}

// halves adds numbers with 16 bits.
//
// Parameters:
//   - values: the values.
func (b *boxes) halves(values ...uint16) {
	for _, v := range values {
		b.u16(v)
	}
}

// time adds a time. Version 1 of a box has more bits for times.
//
// Parameters:
//   - version: the version of the box.
//   - v: the time.
func (b *boxes) time(version byte, v int64) {
	if version == 1 {
		b.u64(uint64(v))
	} else {
		b.u32(uint32(v))
	}
}

// bytes adds bytes.
//
// Parameters:
//   - data: the bytes.
func (b *boxes) bytes(data []byte) { *b = append(*b, data...) }

// text adds a text without its length.
//
// Parameters:
//   - text: the text.
func (b *boxes) text(text string) { *b = append(*b, text...) }

// textZ adds a text and a zero at its end.
//
// Parameters:
//   - text: the text.
func (b *boxes) textZ(text string) { *b = append(append(*b, text...), 0) }

// zeros adds bytes with the value zero.
//
// Parameters:
//   - count: the number of bytes.
func (b *boxes) zeros(count int) { *b = append(*b, make([]byte, count)...) }

// tag adds the code of a codec.
//
// Parameters:
//   - tag: the code. Its first character is in the lowest byte.
func (b *boxes) tag(tag uint32) { *b = binary.LittleEndian.AppendUint32(*b, tag) }

// box adds a box.
//
// Parameters:
//   - name: the name, which has 4 characters.
//   - contents: the function adds the contents.
func (b *boxes) box(name string, contents func()) {
	start := len(*b)
	b.u32(0)
	b.text(name)
	contents()
	b.replace(start, uint32(len(*b)-start))
}

// fullBox adds a box with a version and flags.
//
// Parameters:
//   - name: the name.
//   - version: the version.
//   - flags: the flags, which have 24 bits.
//   - contents: the function adds the contents.
func (b *boxes) fullBox(name string, version byte, flags uint32, contents func()) {
	b.box(name, func() {
		b.u32(uint32(version)<<24 | flags)
		contents()
	})
}

// simpleBox adds a box with bytes.
//
// Parameters:
//   - name: the name.
//   - data: the contents.
func (b *boxes) simpleBox(name string, data []byte) { b.box(name, func() { b.bytes(data) }) }

// counted adds the number of entries and the entries.
//
// Parameters:
//   - entries: the function adds the entries and returns their number.
func (b *boxes) counted(entries func() int) {
	start := len(*b)
	b.u32(0)
	b.replace(start, uint32(entries()))
}

// replace writes a number with 32 bits at a position that the buffer already has.
//
// Parameters:
//   - position: the position.
//   - v: the value.
func (b *boxes) replace(position int, v uint32) { binary.BigEndian.PutUint32((*b)[position:], v) }

// descriptorSize is the size of the header of a descriptor. The size field always has 4 bytes.
const descriptorSize = 5

// descriptor adds the header of a descriptor of MPEG-4.
//
// Parameters:
//   - kind: the type of the descriptor.
//   - size: the size of its contents.
func (b *boxes) descriptor(kind byte, size int) {
	b.byte(kind)
	for shift := 21; shift > 0; shift -= 7 {
		b.byte(byte(size>>shift) | 0x80)
	}
	b.byte(byte(size & 0x7F))
}

// isText tells if a text is not empty and has only correct characters.
//
// Parameters:
//   - text: the text.
func isText(text string) bool { return text != "" && utf8.ValidString(text) }
