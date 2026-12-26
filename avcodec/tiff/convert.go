// This file converts the pixels of a TIFF file after their decompression.
// Copyright (c) 2006 Konstantin Shishkov
// case TIFF_COPYRIGHT:
// ADD_METADATA(count, "copyright", NULL);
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

// Ported to Go from libavcodec/tiff.c in FFmpeg 9.1.

package tiff

import (
	"encoding/binary"
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// resize returns a memory with a known size. The function can use the old memory again. It does not clear the bytes.
//
// Parameters:
//   - memory: the old memory.
//   - size: the number of bytes.
func resize(memory []byte, size int) []byte { return slices.Grow(memory[:0], size)[:size] }

// predict adds the predictions to the pixels of a plane, if the file has a predictor.
//
// Parameters:
//   - t: the plane.
//   - rows: the number of rows that are correct.
func (r *reader) predict(t *target, rows int) error {
	d := &r.tags
	pixel := int(d.bits >> 3)
	if d.isPlanar {
		pixel = max(pixel/int(d.count), 1)
	}
	size := d.width * pixel
	switch descriptor := r.Stream.PixelFormat.Descriptor(); d.predictor {
	case 2:
		if d.photometric == photometricYUV {
			return picture.Unsupported("predictor for these colors")
		}
		for y := range rows {
			switch row := t.row(y)[:size]; {
			case descriptor.Component[0].Depth != 16 || d.isBayer:
				addLeft(row, pixel)
			case descriptor.Flags&avutil.PixelBigEndian != 0:
				addLeftDeep(row, pixel, binary.BigEndian)
			default:
				addLeftDeep(row, pixel, binary.LittleEndian)
			}
		}
	case 3:
		if descriptor.Flags&avutil.PixelFloat == 0 || d.isPlanar {
			return nil // FFmpeg only shows a warning.
		}
		r.line = resize(r.line, size)
		for y := range rows {
			joinFloats(t.row(y)[:size], r.line, int(d.count), descriptor.Flags&avutil.PixelBigEndian != 0)
		}
	}
	return nil
}

// addLeft adds to each byte the byte of the pixel on the left.
//
// Parameters:
//   - row: the row.
//   - pixel: the number of bytes in a pixel.
func addLeft(row []byte, pixel int) {
	switch {
	case pixel == 0:
	case pixel == 1:
		sum := byte(0)
		for i, v := range row {
			sum += v
			row[i] = sum
		}
	default:
		if pixel < len(row) {
			left := row[:len(row)-pixel]
			for i, v := range row[pixel:] {
				row[pixel+i] = v + left[i]
			}
		}
	}
}

// addLeftDeep is [addLeft] for values with 16 bits.
//
// Parameters:
//   - row, pixel: refer to addLeft.
//   - order: the sequence of the bytes in a value.
func addLeftDeep[T binary.ByteOrder](row []byte, pixel int, order T) {
	for i := pixel; i < len(row); i += 2 {
		order.PutUint16(row[i:], order.Uint16(row[i:])+order.Uint16(row[i-pixel:]))
	}
}

// joinFloats adds the predictions to a row of floating-point numbers. The file has the first bytes of all numbers, then the second
// bytes, and so on.
//
// Parameters:
//   - row: the row.
//   - memory: a memory with the size of the row. The function changes it.
//   - count: the number of values in a pixel.
//   - isBig: true if the first byte of a number is the highest one in the frame.
func joinFloats(row, memory []byte, count int, isBig bool) {
	copy(memory, row)
	addLeft(memory, count)
	const size = 4 // The number of bytes in a value.
	group := len(row) / size
	for i := range size {
		position := size - 1 - i
		if isBig {
			position = i
		}
		for j, v := range memory[i*group:][:group] {
			row[j*size+position] = v
		}
	}
}

// invert changes the pixels of a plane in which zero is white.
//
// Parameters:
//   - t: the plane.
func (d *directory) invert(t *target) {
	white := byte(0xFF)
	if t.frame.PixelFormat == avutil.PixelFormatPAL8 {
		white = byte(1<<d.bits - 1)
	}
	for y := range d.height {
		row := t.row(y)
		for i, v := range row {
			row[i] = white - v
		}
	}
}

// convertInk converts cyan, magenta, yellow and black to red, green and blue.
//
// Parameters:
//   - t: the plane with the ink. It can be the plane of the frame.
func (d *directory) convertInk(t *target) {
	switch t.frame.PixelFormat {
	case avutil.PixelFormatRGB0, avutil.PixelFormatRGBA:
		size := int(d.bits >> 3)
		for y := range d.height {
			src, dst := t.row(y), picture.Row(t.frame, 0, y)
			for x := range d.width {
				from, to := src[x*size:][:size], dst[x*4:][:4]
				light := 255 - uint32(from[3])
				alpha := byte(255)
				if size == 5 {
					alpha = from[4]
				}
				for i := range 3 {
					to[i] = byte((255 - uint32(from[i])) * light * 257 >> 16)
				}
				to[3] = alpha
			}
		}
	case avutil.PixelFormatRGBA64BE: // As in FFmpeg, there is no conversion for little-endian files.
		order := binary.BigEndian
		for y := range d.height {
			for pixel := range slices.Chunk(t.row(y)[:8*d.width], 8) {
				light := 65535 - uint64(order.Uint16(pixel[6:]))
				for i := 0; i < 6; i += 2 {
					order.PutUint16(pixel[i:], uint16((65535-uint64(order.Uint16(pixel[i:])))*light*65537>>32))
				}
				order.PutUint16(pixel[6:], 65535)
			}
		}
	}
}
