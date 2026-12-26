// LZW decoder
// Copyright (c) 2003 Fabrice Bellard
// Copyright (c) 2006 Konstantin Shishkov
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

// Ported to Go from libavcodec/lzw.c in FFmpeg 9.1.

// Package lzw decompresses the LZW data of GIF and TIFF files.
//
// The package compress/lzw stops at some errors that FFmpeg ignores. Thus the port has its own decoder.
package lzw

import (
	"fmt"

	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

const (
	mostBits  = 12
	tableSize = 1 << mostBits
	none      = -1 // The value of a code that does not exist.
)

// Decoder decompresses one stream. Call [Decoder.Reset] before the first use.
type Decoder struct {
	source bitio.Bytes
	bits   uint32 // The bits that the decoder read, but did not use.
	count  int    // The number of these bits.
	block  int    // The number of bytes that remain in the current block of a GIF file.
	tiff   bool

	firstSize  int // The size of the codes after a clear code.
	size       int // The size of the next code.
	clear, end int
	first      int // The first code that is not a byte or a command.
	next       int // The number of the next new code.
	limit      int // The size of the codes increases at this number.
	early      int // 1 if the size increases one code early.

	oldFirst, old int // The first byte of the previous code, and the code.

	stack  [tableSize]byte // The bytes of the current code in the inverse order.
	depth  int             // The number of bytes in the stack.
	suffix [tableSize]byte
	prefix [tableSize]uint16
}

// Reset prepares the decoder for a new stream.
//
// Parameters:
//   - size: the number of bits in a byte of the data.
//   - data: the data.
//   - tiff: true for the format of TIFF files, false for the blocks of GIF files.
func (d *Decoder) Reset(size int, data []byte, tiff bool) error {
	if size < 1 || size >= mostBits {
		return fmt.Errorf("LZW codes with %d bits: %w", size, avutil.ErrInvalidData)
	}
	d.source, d.tiff = bitio.NewBytes(data), tiff
	d.bits, d.count, d.block, d.depth = 0, 0, 0, 0
	d.firstSize = size
	d.clear = 1 << size
	d.end, d.first = d.clear+1, d.clear+2
	if d.early = 0; tiff {
		d.early = 1
	}
	d.restart()
	return nil
}

// restart removes all codes from the table.
func (d *Decoder) restart() {
	d.size = d.firstSize + 1
	d.limit = 1 << d.size
	d.next = d.first
	d.oldFirst, d.old = none, none
}

// code reads the next code. At the end of the data, it returns the code for the end.
func (d *Decoder) code() int {
	if d.count < d.size && d.source.Left() <= 0 {
		return d.end
	}
	var code uint32
	if d.tiff {
		for d.count < d.size {
			d.bits = d.bits<<8 | uint32(d.source.Byte())
			d.count += 8
		}
		code = d.bits >> (d.count - d.size)
	} else {
		for d.count < d.size {
			if d.block == 0 {
				d.block = int(d.source.Byte())
			}
			d.bits |= uint32(d.source.Byte()) << d.count
			d.count += 8
			d.block--
		}
		code = d.bits
		d.bits >>= d.size
	}
	d.count -= d.size
	return int(code & (1<<d.size - 1))
}

// Read decompresses bytes and returns their number. It is less than the size of dst at the end of the stream or after an
// error.
//
// Parameters:
//   - dst: the destination.
func (d *Decoder) Read(dst []byte) (n int) {
	if d.end < 0 {
		return 0
	}
	for n < len(dst) {
		for d.depth > 0 {
			d.depth--
			dst[n] = d.stack[d.depth]
			if n++; n == len(dst) {
				return n
			}
		}
		code := d.code()
		if code == d.clear {
			d.restart()
			continue
		}
		if code == d.end || !d.expand(code) {
			d.end = none
			return n
		}
	}
	return n
}

// expand puts the bytes of a code in the stack, and adds a new code to the table. The result is false if the code does not
// exist.
//
// Parameters:
//   - code: the code.
func (d *Decoder) expand(code int) bool {
	c := code
	if c == d.next && d.oldFirst >= 0 {
		d.stack[d.depth] = byte(d.oldFirst)
		d.depth++
		c = d.old
	} else if c >= d.next {
		return false
	}
	for c >= d.first {
		d.stack[d.depth] = d.suffix[c]
		d.depth++
		c = int(d.prefix[c])
	}
	d.stack[d.depth] = byte(c)
	d.depth++
	if d.next < d.limit && d.old >= 0 {
		d.suffix[d.next], d.prefix[d.next] = byte(c), uint16(d.old)
		d.next++
	}
	d.oldFirst, d.old = c, code
	if d.next >= d.limit-d.early && d.size < mostBits {
		d.limit <<= 1
		d.size++
	}
	return true
}

// Finish ignores the data after the last code, and returns the number of bytes in the compressed stream.
func (d *Decoder) Finish() int {
	if d.tiff {
		d.source.Skip(d.source.Left())
	}
	for d.block > 0 && d.source.Left() > 0 {
		d.source.Skip(d.block)
		d.block = int(d.source.Byte())
	}
	return d.source.Position()
}
