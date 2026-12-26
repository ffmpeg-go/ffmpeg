// PNG image format
// Copyright (c) 2003 Fabrice Bellard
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

// Ported to Go from libavcodec/pngdec.c, libavcodec/pngdsp.c and libavcodec/png.c in FFmpeg 9.1.

package png

import (
	"encoding/binary"
	"io"

	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/inflate"
)

// These are the functions that predict the bytes of a row.
const (
	filterNone = iota
	filterSub
	filterUp
	filterAverage
	filterPaeth
)

// pass is one of the seven parts of an interlaced picture. The first bit of a mask is for the first column or row of a square
// with 8x8 pixels.
type pass struct {
	first, shift uint8 // The first column, and the base-2 logarithm of the distance between two columns.

	columns, rows uint8 // The pixels that are in the pass.

	// These are the pixels that get a value in the pass. Thus the picture is complete, but not sharp, if data is missing.
	shownColumns, shownRows uint8
}

// passes gives the parts of an interlaced picture.
var passes = [...]pass{
	{0, 3, 0x01, 0x80, 0xFF, 0xFF},
	{4, 3, 0x01, 0x80, 0x0F, 0xFF},
	{0, 2, 0x11, 0x08, 0xFF, 0x0F},
	{2, 2, 0x11, 0x88, 0x33, 0xFF},
	{0, 1, 0x55, 0x22, 0xFF, 0x33},
	{1, 1, 0x55, 0xAA, 0x55, 0xFF},
	{0, 0, 0xFF, 0x55, 0xFF, 0x55},
}

// rowSize returns the number of bytes in a row of the pass.
//
// Parameters:
//   - width: the width of the picture in pixels.
//   - bits: the number of bits in a pixel.
func (p *pass) rowSize(width, bits int) int {
	if width <= int(p.first) {
		return 0
	}
	return ((width-int(p.first)+1<<p.shift-1)>>p.shift*bits + 7) / 8
}

// has tells if a mask contains a position.
//
// Parameters:
//   - mask: the mask.
//   - at: the column or the row.
func has(mask uint8, at int) bool { return mask<<(at&7)&0x80 != 0 }

// rowReader decompresses the rows of one image and puts them in a frame.
type rowReader struct {
	// These are the properties of the image.
	frame         *avutil.Frame
	left, top     int // The position of the image in the frame. The first one is in bytes.
	width, height int
	bits          int // The number of bits in a pixel.
	size          int // The number of bytes in a pixel, or one if a pixel is smaller.
	interlaced    bool
	loco          bool // The red and blue values depend on the green value.
	depth         int  // The number of bits in a sample.
	alpha         bool

	y, pass int
	done    bool // There are no more rows.
	rowSize int  // The number of bytes in the next row, without the byte for the filter.

	// These are the previous row and the current row of an interlaced image. The previous row is zero for the first row of an
	// image.
	previous, current []byte

	stream inflate.Decoder
	buffer []byte
	filled int // The number of bytes in the buffer.
}

// start prepares the reader for a new image. The caller sets the properties of the image before.
func (r *rowReader) start() {
	r.rowSize = (r.width*r.bits + 7) / 8
	r.previous = append(r.previous[:0], make([]byte, r.rowSize)...)
	r.current = append(r.current[:0], r.previous...)
	r.pass, r.filled = 0, 0
	const usualSize = 1 << 16
	if size := max(2*(r.rowSize+1), usualSize); len(r.buffer) < size {
		r.buffer = make([]byte, size)
	}
	if r.interlaced {
		r.rowSize = passes[0].rowSize(r.width, r.bits)
	}
}

// missing returns the part of the image that the reader did not get, in percent.
func (r *rowReader) missing() int {
	if r.interlaced {
		return 100 - 100*r.pass/(len(passes)-1)
	}
	return 100 - 100*r.y/r.height
}

// add decompresses the next part of the data.
//
// Parameters:
//   - data: the part.
func (r *rowReader) add(data []byte) error {
	// FFmpeg decompresses one row at a time, and stops at the end of the data. If data is missing, the rows that it did not
	// begin are lost. Thus decompress many rows at a time only while there is more data.
	const last = 16
	for len(data) > 0 {
		dst, src := r.buffer[r.filled:], data
		if len(src) > last {
			src = src[:len(src)-last]
		} else {
			dst = r.buffer[r.filled : r.rowSize+1]
		}
		written, read, err := r.stream.Decode(dst, src)
		r.filled += written
		data = data[read:]
		r.takeRows()
		if err != nil {
			if err == io.EOF {
				return nil
			}
			return picture.Invalid("compressed data")
		}
	}
	return nil
}

// takeRows puts the complete rows of the buffer in the frame.
func (r *rowReader) takeRows() {
	at := 0
	for !r.done && r.filled-at > r.rowSize {
		row := r.buffer[at:][:r.rowSize+1]
		at += len(row)
		if r.interlaced {
			r.addToPass(row)
		} else {
			r.addRow(row)
		}
	}
	if r.done {
		at = r.filled // FFmpeg ignores the data after the image.
	}
	r.filled = copy(r.buffer, r.buffer[at:r.filled])
}

// row returns the memory in the frame for a row of the image.
//
// Parameters:
//   - y: the number of the row.
func (r *rowReader) row(y int) []byte { return picture.Row(r.frame, 0, r.top+y)[r.left:] }

// addRow puts a row of an image that is not interlaced in the frame.
//
// Parameters:
//   - data: the number of the filter, then the bytes.
func (r *rowReader) addRow(data []byte) {
	row, above := r.row(r.y)[:r.rowSize], r.previous
	if r.y > 0 {
		above = r.row(r.y - 1)[:r.rowSize]
	}
	unfilter(row, data[0], data[1:], above, r.size)
	// The filter of the next row uses the values before this change.
	if r.loco && r.y > 0 {
		r.addGreen(above)
	}
	if r.y++; r.y == r.height {
		r.done = true
		if r.loco {
			r.addGreen(row)
		}
	}
}

// addGreen adds the green value to the red and blue values.
//
// Parameters:
//   - row: the pixels.
func (r *rowReader) addGreen(row []byte) {
	step := 3
	if r.alpha {
		step = 4
	}
	if r.depth == 16 {
		addGreen(avutil.View[uint16](row[:len(row)&^1]), step)
	} else {
		addGreen(row, step)
	}
}

// addGreen adds the second value of each pixel to the first one and to the third one.
//
// Parameters:
//   - row: the pixels.
//   - step: the number of values in a pixel.
func addGreen[T uint8 | uint16](row []T, step int) {
	for ; len(row) >= 3; row = row[min(step, len(row)):] {
		row[0] += row[1]
		row[2] += row[1]
	}
}

// addToPass puts a row of the current pass in the frame.
//
// Parameters:
//   - data: the number of the filter, then the bytes.
func (r *rowReader) addToPass(data []byte) {
	for used := false; ; {
		p := &passes[r.pass]
		if has(p.rows, r.y) {
			if used {
				return // This row of the frame is for the next row of the pass.
			}
			unfilter(r.current[:r.rowSize], data[0], data[1:], r.previous, r.size)
			r.previous, r.current = r.current, r.previous
			used = true
		}
		if has(p.shownRows, r.y) {
			r.spread(r.row(r.y), p)
		}
		if r.y++; r.y < r.height {
			continue
		}
		clear(r.previous)
		for r.y, r.rowSize = 0, 0; r.rowSize == 0; {
			if r.pass == len(passes)-1 {
				r.done = true
				return
			}
			r.pass++
			r.rowSize = passes[r.pass].rowSize(r.width, r.bits)
		}
	}
}

// spread copies the pixels of a pass to their positions in a row.
//
// Parameters:
//   - dst: the row.
//   - p: the pass.
func (r *rowReader) spread(dst []byte, p *pass) {
	src := r.previous
	if r.bits < 8 {
		each, mask := 8/r.bits, byte(1<<r.bits-1)
		from := 0
		for x := range r.width {
			if has(p.shownColumns, x) {
				value := src[from/each] >> (8 - r.bits - from%each*r.bits) & mask
				shift := 8 - r.bits - x%each*r.bits
				dst[x/each] = dst[x/each]&^(mask<<shift) | value<<shift
			}
			if has(p.columns, x) {
				from++
			}
		}
		return
	}
	size := r.bits / 8
	for x := range r.width {
		if has(p.shownColumns, x) {
			copy(dst[x*size:][:size], src)
		}
		if has(p.columns, x) {
			src = src[size:]
		}
	}
}

// unfilter adds the prediction to a row.
//
// Parameters:
//   - dst: the result.
//   - filter: the number of the filter. An unknown filter changes nothing.
//   - src: the differences.
//   - above: the previous row.
//   - size: the number of bytes in a pixel.
func unfilter(dst []byte, filter uint8, src, above []byte, size int) {
	src, above = src[:len(dst)], above[:len(dst)]
	first := min(size, len(dst))
	switch filter {
	case filterNone:
		copy(dst, src)
	case filterSub:
		copy(dst[:first], src)
		for i := first; i < len(dst); i++ {
			dst[i] = src[i] + dst[i-size]
		}
	case filterUp:
		addBytes(dst, src, above)
	case filterAverage:
		for i := range dst[:first] {
			dst[i] = src[i] + above[i]/2
		}
		for i := first; i < len(dst); i++ {
			dst[i] = src[i] + byte((int(dst[i-size])+int(above[i]))/2)
		}
	case filterPaeth:
		addBytes(dst[:first], src, above)
		if len(dst) > size {
			addPaeth(dst, src, above, size)
		}
	}
}

// addBytes adds two rows.
//
// Parameters:
//   - dst: the result.
//   - a, b: the rows.
func addBytes(dst, a, b []byte) {
	const low, high = 0x7F7F7F7F7F7F7F7F, 0x8080808080808080
	i := 0
	for ; i+8 <= len(dst); i += 8 {
		x, y := binary.LittleEndian.Uint64(a[i:]), binary.LittleEndian.Uint64(b[i:])
		binary.LittleEndian.PutUint64(dst[i:], (x&low+y&low)^(x^y)&high)
	}
	for ; i < len(dst); i++ {
		dst[i] = a[i] + b[i]
	}
}

// addPaeth adds the prediction of Paeth to a row. The caller sets the first pixel.
//
// Parameters:
//   - dst: the result.
//   - src: the differences.
//   - above: the previous row.
//   - size: the number of bytes in a pixel.
func addPaeth(dst, src, above []byte, size int) {
	src, above = src[:len(dst)], above[:len(dst)]
	// Each channel is independent, so the loop can keep its two previous values.
	for channel := range size {
		left, corner := int32(dst[channel]), int32(above[channel])
		for i := channel + size; i < len(dst); i += size {
			up := int32(above[i])
			left = int32(src[i] + byte(paeth(left, up, corner)))
			dst[i] = byte(left)
			corner = up
		}
	}
}

// paeth selects the neighbor that is nearest to the sum of the left one and the upper one without the corner.
//
// Parameters:
//   - left, up, corner: the neighbors.
func paeth(left, up, corner int32) int32 {
	toLeft, toUp := up-corner, left-corner
	toCorner := toLeft + toUp
	toLeft, toUp, toCorner = max(toLeft, -toLeft), max(toUp, -toUp), max(toCorner, -toCorner)
	if toUp <= toCorner {
		corner = up
	}
	if toLeft <= min(toUp, toCorner) {
		corner = left
	}
	return corner
}
