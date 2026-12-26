// conversions from Bayer patterns
// Copyright (C) 2011-2014 Peter Ross <pross@xvid.org>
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

// Ported to Go from libswscale/bayer_template.c and libswscale/swscale_unscaled.c in FFmpeg 9.1.

package swscale

import (
	"encoding/binary"
	"strings"

	"github.com/avsuite-go/ffmpeg/avutil"
)

// bayer calculates the two colors that each pixel of a sensor does not have.
type bayer struct {
	colors [2][2]int // The color of each position in a square of 2x2 pixels: 0 is red, 1 is green and 2 is blue.
	sample layout
	shift  int // The number of bits that the output does not use.
}

// newBayer makes the conversion for a format.
//
// Parameters:
//   - f: the format.
//   - depth: the number of bits in the output.
func newBayer(f format, depth int) *bayer {
	b := &bayer{shift: max(f.PaddedBitsPerPixel()-depth, 0)}
	order := strings.TrimPrefix(f.Name, "bayer_")
	for i := range 4 {
		b.colors[i/2][i%2] = strings.IndexByte("rgb", order[i])
	}
	size := f.PaddedBitsPerPixel() / 8
	b.sample = layout{step: size, bytes: size, mask: 1<<(8*size) - 1, big: f.isBigEndian()}
	return b
}

// row calculates the colors of a row.
//
// Parameters:
//   - dst: the red, green and blue values of the pixels.
//   - src: the source.
//   - y: the index of the row.
//   - lines: memory for three rows of samples.
func (b *bayer) row(dst []uint16, src *picture, y int, lines *[3][]uint16) {
	width, height := src.width, src.height
	other, border := y^1, y < 2 || y&^1 >= height-2
	if height&1 != 0 && y >= height-2 {
		other, border = 2*height-3-y, true // The last square uses the rows in the opposite order.
	}
	get := func(i, y int) []uint16 {
		load(lines[i], src.row(0, min(max(y, 0), height-1)), b.sample)
		return lines[i]
	}
	line, colors := get(1, y), &b.colors[y&1]
	if border {
		b.square(dst, line, get(0, other), colors, 0, width)
		return
	}
	above, below := get(0, y-1), get(2, y+1)
	second, last := above, max(2, (width-1)&^1)
	if other > y {
		second = below
	}
	b.square(dst, line, second, colors, 0, min(2, width))
	b.square(dst, line, second, colors, last, width)
	for x := 2; x < last; x++ {
		own := colors[x&1]
		pixel := dst[3*x : 3*x+3]
		pixel[own] = line[x] >> b.shift
		sides := uint32(line[x-1]) + uint32(line[x+1])
		ends := uint32(above[x]) + uint32(below[x])
		if own == 1 {
			pixel[colors[x&1^1]] = uint16(sides >> (1 + b.shift))
			pixel[2-colors[x&1^1]] = uint16(ends >> (1 + b.shift))
			continue
		}
		pixel[1] = uint16((sides + ends) >> (2 + b.shift))
		corners := uint32(above[x-1]) + uint32(above[x+1]) + uint32(below[x-1]) + uint32(below[x+1])
		pixel[2-own] = uint16(corners >> (2 + b.shift))
	}
}

// square calculates pixels at the borders. It uses only the samples in the same square of 2x2 pixels.
//
// Parameters:
//   - dst: the red, green and blue values.
//   - line: the samples of the row.
//   - other: the samples of the second row of the square.
//   - colors: the colors of the row.
//   - from, to: the positions of the pixels.
func (b *bayer) square(dst, line, other []uint16, colors *[2]int, from, to int) {
	for x := from; x < to; x++ {
		side := x ^ 1
		if side >= len(line) {
			side = max(x-1, 0)
		}
		pixel := dst[3*x : 3*x+3]
		own := colors[x&1]
		if own == 1 {
			pixel[1] = line[x] >> b.shift
			pixel[colors[x&1^1]] = line[side] >> b.shift
			pixel[2-colors[x&1^1]] = other[x] >> b.shift
			continue
		}
		pixel[own] = line[x] >> b.shift
		pixel[1] = uint16((uint32(line[side]) + uint32(other[x])) >> (1 + b.shift))
		pixel[2-own] = other[side] >> b.shift
	}
}

// newLines allocates the memory for [bayer.row].
//
// Parameters:
//   - width: the width of the picture.
func newLines(width int) (lines [3][]uint16) {
	for i := range lines {
		lines[i] = make([]uint16, width)
	}
	return lines
}

// bayerFor makes a step that converts a Bayer pattern. If the output format is not possible, it returns nil.
//
// Parameters:
//   - src, dst: the formats.
//   - colors: the conversion from RGB to YUV.
func bayerFor(src, dst format, colors *rgbToYUV) step {
	if !src.isBayer() {
		return nil
	}
	switch dst.PixelFormat {
	case avutil.PixelFormatRGB24:
		b := newBayer(src, 8)
		return &simpleStep{1, func(dst, src *picture, y, height int) {
			lines, row := newLines(src.width), make([]uint16, 3*src.width)
			for ; height > 0; y, height = y+1, height-1 {
				b.row(row, src, y, &lines)
				out := dst.row(0, y)[:len(row)]
				for i, v := range row {
					out[i] = byte(v)
				}
			}
		}}
	case avutil.PixelFormatRGB48LE:
		b := newBayer(src, 16)
		return &simpleStep{1, func(dst, src *picture, y, height int) {
			lines, row := newLines(src.width), make([]uint16, 3*src.width)
			for ; height > 0; y, height = y+1, height-1 {
				b.row(row, src, y, &lines)
				out := dst.row(0, y)
				for i, v := range row {
					binary.LittleEndian.PutUint16(out[2*i:], v)
				}
			}
		}}
	case avutil.PixelFormatYUV420P:
		b := newBayer(src, 8)
		// FFmpeg uses the coefficients of red for blue, and the opposite.
		swap := func(k [3]int32) [3]int32 { return [3]int32{k[2], k[1], k[0]} }
		swapped := &rgbToYUV{y: swap(colors.y), u: swap(colors.v), v: swap(colors.u)}
		return halfStep(swapped, func(src *picture) func(row []uint16, y int) {
			lines := newLines(src.width)
			return func(row []uint16, y int) { b.row(row, src, y, &lines) }
		})
	}
	return nil
}

// halfStep makes a step that converts RGB to YUV420P. Each chroma sample comes from the mean of four pixels.
//
// Parameters:
//   - colors: the conversion from RGB to YUV.
//   - open: the function that makes a reader of rows. Each worker uses a different reader. The reader gives the red,
//     green and blue values of a row.
func halfStep(colors *rgbToYUV, open func(src *picture) func(row []uint16, y int)) step {
	apply := func(k *[3]int32, r, g, b, offset int32) byte {
		return byte((k[0]*r+k[1]*g+k[2]*b)>>rgbToYUVShift + offset)
	}
	return &simpleStep{2, func(dst, src *picture, y, height int) {
		read := open(src)
		first, second := make([]uint16, 3*src.width), make([]uint16, 3*src.width)
		for ; height > 0; y, height = y+2, height-2 {
			read(first, y)
			low := second
			if y+1 < src.height {
				read(second, y+1)
			} else {
				low = first
			}
			for i, row := range [][]uint16{first, low}[:min(2, height)] {
				out := dst.row(0, y+i)[:src.width]
				for x := range out {
					out[x] = apply(&colors.y, int32(row[3*x]), int32(row[3*x+1]), int32(row[3*x+2]), 16)
				}
			}
			u, v := dst.row(1, y/2), dst.row(2, y/2)
			for x := range ceilShift(src.width, 1) {
				left, right := 6*x, min(6*x+3, 3*src.width-3)
				mean := func(c int) int32 {
					return int32(uint32(first[left+c])+uint32(first[right+c])+uint32(low[left+c])+uint32(low[right+c])) >> 2
				}
				r, g, b := mean(0), mean(1), mean(2)
				u[x], v[x] = apply(&colors.u, r, g, b, 128), apply(&colors.v, r, g, b, 128)
			}
		}
	}}
}
