// fast conversion from YUV to RGB
// Copyright (C) 2001-2012 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libswscale/yuv2rgb.c in FFmpeg 9.1.

package swscale

import "github.com/avsuite-go/ffmpeg/avutil"

// fastRGBFormats has the outputs of [fastRGB].
var fastRGBFormats = formatSet(`bgr48+ rgb48+ argb abgr rgba bgra rgb24 bgr24 rgb565+ bgr565+ rgb555+ bgr555+ rgb444le
	bgr444le rgb8 bgr8 rgb4 bgr4 rgb4_byte bgr4_byte monob gbrp`)

// fastRGB converts YUV with 8 bits to RGB without a change of the size. Each two pixels use one chroma sample.
type fastRGB struct {
	tableWriter[int16]
}

// fastRGBFor makes a [fastRGB] if the formats and the options permit it. If not, it returns nil.
//
// Parameters:
//   - src, dst: the formats.
//   - o: the options.
//   - height: the height of the picture.
//   - colors: the function that calculates the conversion of the colors.
func fastRGBFor(src, dst format, o *Options, height int, colors func() *yuvToRGB) step {
	switch src.PixelFormat {
	case avutil.PixelFormatYUV420P, avutil.PixelFormatYUV422P, avutil.PixelFormatYUVA420P:
	default:
		return nil
	}
	if !fastRGBFormats[dst.PixelFormat] || o.Flags&AccurateRounding != 0 || height&1 != 0 ||
		o.Dither != DitherBayer && o.Dither != DitherAuto {
		return nil
	}
	w := newTableWriter[int16](dst, colors())
	if dst.BitsPerPixel() == 12 {
		w.dither = func(y int) [3][8]uint8 {
			row := *dither4x4x16.row(y)
			return [3][8]uint8{row, row, row}
		}
	}
	return &fastRGB{*w}
}

func (f *fastRGB) start(*picture) {}
func (f *fastRGB) alignment() int { return 2 }
func (f *fastRGB) serial() bool   { return false }

func (f *fastRGB) run(_ int, dst, src *picture, y, height int) {
	for ; height > 0; y, height = y+1, height-1 {
		luma := src.row(0, y)[:src.width]
		if f.isMono() {
			f.mono(dst.row(0, y), luma, y)
			continue
		}
		u, v := src.row(1, y>>src.ChromaShiftY), src.row(2, y>>src.ChromaShiftY)
		if f.isPlanar() || f.depth() == 16 {
			f.bytes(dst, y, luma, u, v)
			continue
		}
		f.pairs(dst.row(0, y), y, luma, u, v)
		if f.has(avutil.PixelAlpha) && src.has(avutil.PixelAlpha) {
			copyWords(dst.row(0, y)[f.stores[3].offset:], src.row(3, y), 4, 1, 1, src.width, false)
		}
	}
}

// pairs writes a row of a packed format.
//
// Parameters:
//   - row: the output row.
//   - y: the index of the row.
//   - luma, u, v: the source rows.
func (f *fastRGB) pairs(row []byte, y int, luma, u, v []byte) {
	width := len(luma)
	row = row[:(width*f.PaddedBitsPerPixel()+7)/8]
	if f.colors.formula != nil {
		levelBytes.Best(row, luma, u, v, f.colors)
		return
	}
	var dither, tail [3][8]uint8
	if f.dither != nil {
		dither = f.dither(y)
		// FFmpeg starts the pattern again for two pixels after the last group of four pixels.
		tail = dither
		for i := range tail {
			copy(tail[i][4:6], dither[i][:2])
		}
	}
	c := f.colors
	for x := 0; x < width; x += 2 {
		red, green, blue := c.pick(int32(u[x/2]), int32(v[x/2]))
		first := int32(luma[x])
		pattern, second := &dither, first
		if x+1 < width {
			second = int32(luma[x+1])
			if x&4 != 0 && x == width&^3 {
				pattern = &tail
			}
		}
		f.put(row, x, c.red[red-tableMargin:], c.green[green-tableMargin:], c.blue[blue-tableMargin:],
			[2]int32{first, second}, pattern)
	}
	if width&1 != 0 && f.has(avutil.PixelBitstream) {
		row[width/2] <<= 4 // FFmpeg writes the last pixel of an odd width to the high bits.
	}
}

// bytes writes a row of a format that has whole bytes. The formats with 16 bits get the same byte two times.
//
// Parameters: refer to [fastRGB.pairs].
func (f *fastRGB) bytes(dst *picture, y int, luma, u, v []byte) {
	var tables [3][]uint32
	c := f.colors
	var rows [3][]byte
	step, size := f.stores[0].step, f.depth()/8
	for i := range rows {
		rows[i] = f.row(dst, i, y)[f.stores[i].offset:]
	}
	for x, value := range luma {
		if x&1 == 0 {
			red, green, blue := c.pick(int32(u[x/2]), int32(v[x/2]))
			tables = [3][]uint32{c.red[red:], c.green[green:], c.blue[blue:]}
		}
		for i, table := range tables {
			level := byte(table[value])
			for b := range size {
				rows[i][x*step+b] = level
			}
		}
	}
}

// mono writes a row with one bit for each pixel.
//
// Parameters:
//   - row: the output row.
//   - luma: the source row.
//   - y: the index of the row.
func (f *fastRGB) mono(row, luma []byte, y int) {
	_, green, _ := f.colors.pick(128, 128)
	table, dither := f.colors.green[green:], dither8x8x220.row(y)
	clear(row[:ceilShift(len(luma), 3)])
	for x, value := range luma {
		row[x>>3] |= byte(table[int(value)+int(dither[x&7])]) << (^x & 7)
	}
}
