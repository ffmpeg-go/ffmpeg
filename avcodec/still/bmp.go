// BMP image format decoder
// Copyright (c) 2005 Mans Rullgard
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

// Ported to Go from libavcodec/bmp.c in FFmpeg 9.1.

package still

import (
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec/msrle"
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

const bmpFileHeader = 14 // The number of bytes before the header of the image.

// bmpCompression tells how the file contains the pixels.
type bmpCompression uint32

// These are the values of [bmpCompression].
const (
	bmpRGB bmpCompression = iota
	bmpRLE8
	bmpRLE4
	bmpBitFields // The file tells which bits contain each color.
)

// bmpHeader contains the information about the image.
type bmpHeader struct {
	start       int // The position of the pixels.
	size        int // The number of bytes of the header.
	width       int
	height      int // If the height is negative, the first row is at the top.
	bits        int // The number of bits in a pixel.
	compression bmpCompression
	masks       [3]uint32 // The bits of red, green and blue.
	alpha       bool
	colors      int // The number of colors in the palette, or zero for all.
}

// paletteSize returns the number of bytes between the header and the pixels.
func (h *bmpHeader) paletteSize() int { return h.start - h.size - bmpFileHeader }

// compressed tells if the pixels are in runs.
func (h *bmpHeader) compressed() bool { return h.compression == bmpRLE4 || h.compression == bmpRLE8 }

// readBMPHeader reads the header.
//
// Parameters:
//   - r: the file.
func readBMPHeader(r *bitio.Bytes) (h bmpHeader, err error) {
	total := r.Left()
	if total < bmpFileHeader || string(r.Next(2)) != "BM" {
		return h, picture.Invalid("start of the file")
	}
	fileSize := min(int(r.Little32()), total)
	r.Skip(4)
	h.start, h.size = int(r.Little32()), int(r.Little32())
	if h.paletteSize() < 0 {
		return h, picture.Invalid("size of the header")
	}
	if fileSize == bmpFileHeader || fileSize == h.size+bmpFileHeader {
		fileSize = total - 2 // Some programs write the size of the header here.
	}
	if fileSize <= h.start {
		return h, picture.Invalid("size of the file")
	}

	switch h.size {
	case 12:
		h.width, h.height = int(r.Little16()), int(r.Little16())
	case 40, 56, 64, 108, 124:
		h.width, h.height = int(int32(r.Little32())), int(int32(r.Little32()))
	default:
		return h, picture.Unsupported("size of the header")
	}
	if r.Little16() != 1 {
		return h, picture.Invalid("number of planes")
	}
	h.bits = int(r.Little16())
	if h.size == 12 {
		return h, nil
	}
	if h.compression = bmpCompression(r.Little32()); h.compression > bmpBitFields {
		return h, picture.Invalid("compression")
	}
	r.Skip(12)
	h.colors = int(r.Little32())
	r.Skip(4)
	if h.compression == bmpBitFields {
		h.masks = [3]uint32{r.Little32(), r.Little32(), r.Little32()}
		h.alpha = h.size > 40 && r.Little32() != 0
	}
	return h, nil
}

// bmpMasks gives the pixel format for the bits of red, green and blue.
var bmpMasks = map[int]map[[3]uint32]avutil.PixelFormat{
	32: {
		{0xFF000000, 0xFF0000, 0xFF00}: avutil.PixelFormat0BGR,
		{0xFF0000, 0xFF00, 0xFF}:       avutil.PixelFormatBGR0,
		{0xFF00, 0xFF0000, 0xFF000000}: avutil.PixelFormat0RGB,
		{0xFF, 0xFF00, 0xFF0000}:       avutil.PixelFormatRGB0,
	},
	16: {
		{0xF800, 0x7E0, 0x1F}: avutil.PixelFormatRGB565LE,
		{0x7C00, 0x3E0, 0x1F}: avutil.PixelFormatRGB555LE,
		{0xF00, 0xF0, 0xF}:    avutil.PixelFormatRGB444LE,
	},
}

// withAlpha gives the pixel format that also has an alpha value.
var withAlpha = map[avutil.PixelFormat]avutil.PixelFormat{
	avutil.PixelFormat0BGR: avutil.PixelFormatABGR, avutil.PixelFormatBGR0: avutil.PixelFormatBGRA,
	avutil.PixelFormat0RGB: avutil.PixelFormatARGB, avutil.PixelFormatRGB0: avutil.PixelFormatRGBA,
}

// format returns the pixel format.
func (h *bmpHeader) format() (avutil.PixelFormat, error) {
	switch {
	case (h.bits == 16 || h.bits == 32) && h.compression == bmpBitFields:
		format, found := bmpMasks[h.bits][h.masks]
		if !found {
			return 0, picture.Invalid("bits of the colors")
		}
		if alpha, found := withAlpha[format]; found && h.alpha {
			format = alpha
		}
		return format, nil
	case h.bits == 32:
		return avutil.PixelFormatBGRA, nil
	case h.bits == 24:
		return avutil.PixelFormatBGR24, nil
	case h.bits == 16 && h.compression == bmpRGB:
		return avutil.PixelFormatRGB555LE, nil
	case (h.bits == 8 || h.bits == 4 || h.bits == 1) && h.paletteSize() > 0:
		return avutil.PixelFormatPAL8, nil
	case h.bits == 8:
		return avutil.PixelFormatGRAY8, nil
	}
	return 0, picture.Invalid("number of bits")
}

// readBMP reads a BMP file. Refer to [picture.Function].
func readBMP(b *picture.Base, data []byte) (*avutil.Frame, error) {
	r := bitio.NewBytes(data)
	h, err := readBMPHeader(&r)
	if err != nil {
		return nil, err
	}
	if err := b.SetSize(h.width, max(h.height, -h.height)); err != nil {
		return nil, err
	}
	if b.Stream.PixelFormat, err = h.format(); err != nil {
		return nil, err
	}

	pixels := bitio.NewBytes(data[h.start:])
	stride := (h.width*h.bits + 31) / 32 * 4
	if !h.compressed() && stride*b.Stream.Height > pixels.Left() {
		stride = (h.width*h.bits + 7) / 8 // Some programs do not write the padding.
		if stride*b.Stream.Height > pixels.Left() {
			return nil, picture.Invalid("size of the image")
		}
	}
	f, err := b.NewFrame()
	if err != nil {
		return nil, err
	}
	if f.PixelFormat == avutil.PixelFormatPAL8 {
		r.Seek(bmpFileHeader + h.size)
		if err := h.readPalette(&r, picture.Palette(f)); err != nil {
			return nil, err
		}
	}

	if h.compressed() {
		_ = msrle.Decode(f, h.bits, &pixels) // As in FFmpeg, the user gets the part before an error.
		if h.height < 0 {
			flip(f)
		}
	} else {
		h.copyPixels(f, &pixels, stride)
	}
	if f.PixelFormat == avutil.PixelFormatBGRA && transparent(f) {
		// Many programs write zero in the bits that have no function.
		f.PixelFormat, b.Stream.PixelFormat = avutil.PixelFormatBGR0, avutil.PixelFormatBGR0
	}
	return f, nil
}

// readPalette reads the colors. A color has three or four bytes.
//
// Parameters:
//   - r: the file at the position of the palette.
//   - palette: the colors.
func (h *bmpHeader) readPalette(r *bitio.Bytes, palette []uint32) error {
	colors := 1 << h.bits
	if h.size == 12 {
		colors = min(len(palette), h.paletteSize()/3)
	} else if h.colors != 0 && h.colors <= colors {
		colors = h.colors
	}
	size := h.paletteSize()
	if size < 3*colors {
		return picture.Invalid("size of the palette")
	}
	read := r.Little24
	if size >= 4*colors {
		read = r.Little32
	}
	for i := range palette[:colors] {
		palette[i] = picture.Opaque | read()
	}
	return nil
}

// copyPixels reads the pixels that are not compressed.
//
// Parameters:
//   - f: the frame.
//   - r: the pixels.
//   - stride: the number of bytes in a row of the file.
func (h *bmpHeader) copyPixels(f *avutil.Frame, r *bitio.Bytes, stride int) {
	for y := range f.Height {
		if h.height > 0 {
			y = f.Height - 1 - y
		}
		row, src := picture.Row(f, 0, y), r.Next(stride)
		if h.bits < 8 {
			picture.Unpack(row[:f.Width], src, h.bits)
		} else {
			copy(row, src)
		}
	}
}

// flip changes the order of the rows of a frame with one plane.
//
// Parameters:
//   - f: the frame.
func flip(f *avutil.Frame) {
	saved := make([]byte, f.Linesize[0])
	for top, bottom := 0, f.Height-1; top < bottom; top, bottom = top+1, bottom-1 {
		a, b := picture.Row(f, 0, top), picture.Row(f, 0, bottom)
		copy(saved, a)
		copy(a, b)
		copy(b, saved)
	}
}

// transparent tells if the high byte of all pixels with four bytes is zero.
//
// Parameters:
//   - f: the frame.
func transparent(f *avutil.Frame) bool {
	for y := range f.Height {
		pixels := avutil.View[uint32](picture.Row(f, 0, y))[:f.Width]
		if slices.ContainsFunc(pixels, func(p uint32) bool { return p&picture.Opaque != 0 }) {
			return false
		}
	}
	return true
}
