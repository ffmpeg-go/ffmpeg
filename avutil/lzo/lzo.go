// LZO 1x decompression
// Copyright (c) 2006 Reimar Doeffinger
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

// Ported to Go from libavutil/lzo.c in FFmpeg 9.1.

// Package lzo decompresses data in the format LZO 1x.
package lzo

import (
	"errors"
	"fmt"

	"github.com/avsuite-go/ffmpeg/avutil"
)

// ErrFull is the error if the output is larger than the limit.
var ErrFull = errors.New("the decompressed data is too large")

var errInput = fmt.Errorf("the LZO data is not correct: %w", avutil.ErrInvalidData)

// decoder contains the input and the output.
type decoder struct {
	in    []byte
	out   []byte
	limit int
	err   error
}

// fail records the first error.
//
// Parameters:
//   - err: the error.
func (d *decoder) fail(err error) {
	if d.err == nil {
		d.err = err
	}
}

// next returns the next byte of the input.
func (d *decoder) next() int {
	if len(d.in) == 0 {
		d.fail(errInput)
		return 1
	}
	b := d.in[0]
	d.in = d.in[1:]
	return int(b)
}

// length reads the length of a match or of a copy. Zero bytes make the length larger.
//
// Parameters:
//   - first: the byte with the start of the length.
//   - mask: the bits of the length in this byte.
func (d *decoder) length(first, mask int) int {
	count := first & mask
	if count != 0 {
		return count
	}
	for {
		b := d.next()
		if b != 0 {
			return count + mask + b
		}
		count += 255
	}
}

// room returns the number of bytes that the output can have, and records an error if this is less than necessary.
//
// Parameters:
//   - count: the necessary number of bytes.
func (d *decoder) room(count int) int {
	if left := d.limit - len(d.out); count > left {
		d.fail(ErrFull)
		return left
	}
	return count
}

// literals copies bytes from the input.
//
// Parameters:
//   - count: the number of bytes.
func (d *decoder) literals(count int) {
	if count > len(d.in) {
		d.fail(errInput)
		count = len(d.in)
	}
	count = d.room(count)
	d.out = append(d.out, d.in[:count]...)
	d.in = d.in[count:]
}

// match copies bytes from the output. The two areas can overlap, thus the bytes can be a pattern that repeats.
//
// Parameters:
//   - back: the distance to the first byte.
//   - count: the number of bytes.
func (d *decoder) match(back, count int) {
	if back > len(d.out) {
		d.fail(errInput)
		return
	}
	count = d.room(count)
	for count > 0 {
		start := len(d.out) - back
		n := min(count, back)
		d.out = append(d.out, d.out[start:start+n]...)
		count -= n
	}
}

// Decode decompresses a block.
//
// Parameters:
//   - in: the compressed data.
//   - limit: the largest permitted size of the result.
func Decode(in []byte, limit int) ([]byte, error) {
	d := &decoder{in: in, limit: limit}
	if len(in) == 0 {
		return nil, errInput
	}
	if limit <= 0 {
		return nil, ErrFull
	}
	d.out = make([]byte, 0, min(3*len(in), limit))
	x := d.next()
	if x > 17 {
		d.literals(x - 17)
		if x = d.next(); x < 16 {
			d.fail(errInput)
		}
	}
	afterLiterals := 0 // The number of bytes that the last instruction copied from the input.
	for d.err == nil {
		var count, back int
		switch {
		case x > 63:
			count = x>>5 - 1
			back = d.next()<<3 + x>>2&7 + 1
		case x > 31:
			count = d.length(x, 31)
			x = d.next()
			back = d.next()<<6 + x>>2 + 1
		case x > 15:
			count = d.length(x, 7)
			back = 1<<14 + x&8<<11
			x = d.next()
			if back += d.next()<<6 + x>>2; back == 1<<14 { // This is the mark at the end.
				if count != 1 {
					d.fail(errInput)
				}
				return d.out, d.err
			}
		case afterLiterals == 0:
			d.literals(d.length(x, 15) + 3)
			if x = d.next(); x > 15 {
				continue
			}
			count = 1
			back = 1<<11 + d.next()<<2 + x>>2 + 1
		default:
			back = d.next()<<2 + x>>2 + 1
		}
		if d.err != nil {
			break
		}
		d.match(back, count+2)
		afterLiterals = x & 3
		d.literals(afterLiterals)
		x = d.next()
	}
	return d.out, d.err
}
