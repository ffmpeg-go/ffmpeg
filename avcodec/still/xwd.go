// XWD image format
// Copyright (c) 2012 Paul B Mahol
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

// Ported to Go from libavcodec/xwddec.c and libavcodec/xwd.h in FFmpeg 9.1.

package still

import (
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

const (
	xwdVersion    = 7
	xwdHeaderSize = 100
	xwdColorSize  = 12 // The number of bytes of a color in the palette.
	xwdPixels     = 2  // The type of an image in which the bits of a pixel are together.
)

// xwdClass tells how the numbers in the image give the colors.
type xwdClass uint32

// These are the values of [xwdClass].
const (
	xwdStaticGray xwdClass = iota
	xwdGrayScale
	xwdStaticColor
	xwdPseudoColor
	xwdTrueColor
	xwdDirectColor
)

// xwdLayout describes the pixels of a file.
type xwdLayout struct {
	bits, depth int // The number of bits in a pixel, with and without padding.
	red, blue   uint32
	bigEndian   bool
}

// xwdColors gives the pixel formats for the pixels that contain a color. The first format has the big-endian order, and the
// second one the little-endian order.
var xwdColors = map[xwdLayout][2]avutil.PixelFormat{
	{bits: 16, depth: 15, red: 0x7C00, blue: 0x1F}: {avutil.PixelFormatRGB555BE, avutil.PixelFormatRGB555LE},
	{bits: 16, depth: 15, red: 0x1F, blue: 0x7C00}: {avutil.PixelFormatBGR555BE, avutil.PixelFormatBGR555LE},
	{bits: 16, depth: 16, red: 0xF800, blue: 0x1F}: {avutil.PixelFormatRGB565BE, avutil.PixelFormatRGB565LE},
	{bits: 16, depth: 16, red: 0x1F, blue: 0xF800}: {avutil.PixelFormatBGR565BE, avutil.PixelFormatBGR565LE},
	{bits: 24, red: 0xFF0000, blue: 0xFF}:          {avutil.PixelFormatRGB24, avutil.PixelFormatBGR24},
	{bits: 24, red: 0xFF, blue: 0xFF0000}:          {avutil.PixelFormatBGR24, avutil.PixelFormatRGB24},
	{bits: 32, red: 0xFF0000, blue: 0xFF}:          {avutil.PixelFormatARGB, avutil.PixelFormatBGRA},
	{bits: 32, red: 0xFF, blue: 0xFF0000}:          {avutil.PixelFormatABGR, avutil.PixelFormatRGBA},
}

// format returns the pixel format of a file.
//
// Parameters:
//   - class: the type of the colors.
//   - green: the bits of the green value.
func (l xwdLayout) format(class xwdClass, green uint32) (avutil.PixelFormat, error) {
	bits, depth := l.bits, l.depth
	switch class {
	case xwdStaticGray, xwdGrayScale:
		switch {
		case bits != 1 && bits != 8:
			return avutil.PixelNone, picture.Invalid("number of bits")
		case bits == 1 && depth == 1:
			return avutil.PixelFormatMONOWHITE, nil
		case bits == 8 && depth == 8:
			return avutil.PixelFormatGRAY8, nil
		}
	case xwdStaticColor, xwdPseudoColor:
		if bits == 8 {
			return avutil.PixelFormatPAL8, nil
		}
	case xwdTrueColor, xwdDirectColor:
		if bits != 16 && bits != 24 && bits != 32 {
			return avutil.PixelNone, picture.Invalid("number of bits")
		}
		wantGreen := uint32(0xFF00)
		if bits != 16 {
			l.depth = 0 // The depth has no effect.
		} else if wantGreen = 0x7E0; depth == 15 {
			wantGreen = 0x3E0
		}
		order := 1
		if l.bigEndian {
			order = 0
		}
		l.bigEndian = false
		if formats, found := xwdColors[l]; found && green == wantGreen {
			return formats[order], nil
		}
	default:
		return avutil.PixelNone, picture.Invalid("type of the colors")
	}
	return avutil.PixelNone, picture.Unsupported("pixel format")
}

// readXWD reads an XWD file. Refer to [picture.Function].
func readXWD(b *picture.Base, data []byte) (*avutil.Frame, error) {
	if len(data) < xwdHeaderSize {
		return nil, picture.Invalid("size of the header")
	}
	r := bitio.NewBytes(data)
	headerSize, version := int(r.Big32()), r.Big32()
	if version != xwdVersion || len(data) < headerSize || headerSize < xwdHeaderSize {
		return nil, picture.Invalid("header")
	}
	kind, depth := r.Big32(), r.Big32()
	width, height := int(int32(r.Big32())), int(int32(r.Big32()))
	offset, order, unit, bitOrder, pad := r.Big32(), r.Big32(), r.Big32(), r.Big32(), r.Big32()
	bits, stride, class := r.Big32(), int(r.Big32()), xwdClass(r.Big32())
	red, green, blue := r.Big32(), r.Big32(), r.Big32()
	r.Skip(8)
	colors := int(r.Big32())
	r.Seek(headerSize)
	if err := b.SetSize(width, height); err != nil {
		return nil, err
	}
	// wordSize tells if a number of bits is correct for a word.
	wordSize := func(bits uint32) bool { return bits == 8 || bits == 16 || bits == 32 }
	switch {
	case offset != 0:
		return nil, picture.Unsupported("offset of the pixels")
	case kind > xwdPixels, depth == 0, depth > 32, order > 1, bitOrder > 1, !wordSize(unit), !wordSize(pad), bits == 0, bits > 32,
		colors > 256:
		return nil, picture.Invalid("header")
	}
	size := (width*int(bits) + int(pad) - 1) &^ (int(pad) - 1) / 8
	if stride < size || r.Left() < colors*xwdColorSize+height*stride {
		return nil, picture.Invalid("size of the image")
	}
	if kind != xwdPixels {
		return nil, picture.Unsupported("type of the image")
	}
	format, err := xwdLayout{int(bits), int(depth), red, blue, order == 1}.format(class, green)
	if err != nil {
		return nil, err
	}
	b.Stream.PixelFormat = format
	f, err := b.NewFrame()
	if err != nil {
		return nil, err
	}
	switch class {
	case xwdStaticColor, xwdPseudoColor:
		palette := picture.Palette(f)
		for i := range colors {
			color := r.Next(xwdColorSize) // The number of the color, and then red, green and blue with 16 bits.
			palette[i] = picture.Opaque | uint32(color[4])<<16 | uint32(color[6])<<8 | uint32(color[8])
		}
	case xwdTrueColor, xwdDirectColor:
		r.Skip(colors * xwdColorSize)
	}
	for y := range height {
		copy(picture.Row(f, 0, y), r.Next(stride)[:size])
	}
	return f, nil
}
