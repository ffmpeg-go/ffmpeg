// The pixel formats of JPEG 2000
// Copyright (c) 2007 Kamil Nowosad
// Copyright (c) 2013 Nicolas Bertrand <nicoinattendu@gmail.com>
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

// Ported to Go from libavcodec/jpeg2000dec.c in FFmpeg 9.1.

package jpeg2000

import (
	"slices"

	"github.com/avsuite-go/ffmpeg/avutil"
)

// These are the color spaces in the boxes around a codestream.
const (
	colorRGB  = 16
	colorGray = 17
	colorYUV  = 18
)

// The profiles for digital cinema use the XYZ color space.
const (
	profileCinema2K = 3
	profileCinema4K = 4
)

// These are the possible formats for each color space. A format with fewer bits is before a similar one with more bits.
var (
	formatsRGB = []avutil.PixelFormat{
		avutil.PixelFormatPAL8, avutil.PixelFormatRGB24, avutil.PixelFormatRGBA, avutil.PixelFormatRGB48LE, avutil.PixelFormatRGBA64LE,
	}
	formatsGray = []avutil.PixelFormat{
		avutil.PixelFormatGRAY8, avutil.PixelFormatYA8, avutil.PixelFormatGRAY16LE, avutil.PixelFormatYA16LE,
	}
	formatsYUV = []avutil.PixelFormat{
		avutil.PixelFormatYUV410P, avutil.PixelFormatYUV411P, avutil.PixelFormatYUVA420P,
		avutil.PixelFormatYUV420P, avutil.PixelFormatYUV422P, avutil.PixelFormatYUVA422P,
		avutil.PixelFormatYUV440P, avutil.PixelFormatYUV444P, avutil.PixelFormatYUVA444P,
		avutil.PixelFormatYUV420P9LE, avutil.PixelFormatYUV422P9LE, avutil.PixelFormatYUV444P9LE,
		avutil.PixelFormatYUVA420P9LE, avutil.PixelFormatYUVA422P9LE, avutil.PixelFormatYUVA444P9LE,
		avutil.PixelFormatYUV420P10LE, avutil.PixelFormatYUV422P10LE, avutil.PixelFormatYUV444P10LE,
		avutil.PixelFormatYUVA420P10LE, avutil.PixelFormatYUVA422P10LE, avutil.PixelFormatYUVA444P10LE,
		avutil.PixelFormatYUV420P12LE, avutil.PixelFormatYUV422P12LE, avutil.PixelFormatYUV444P12LE,
		avutil.PixelFormatYUV420P14LE, avutil.PixelFormatYUV422P14LE, avutil.PixelFormatYUV444P14LE,
		avutil.PixelFormatYUV420P16LE, avutil.PixelFormatYUV422P16LE, avutil.PixelFormatYUV444P16LE,
		avutil.PixelFormatYUVA420P16LE, avutil.PixelFormatYUVA422P16LE, avutil.PixelFormatYUVA444P16LE,
	}
	formatXYZ  = avutil.PixelFormatXYZ12LE
	formatsXYZ = slices.Concat([]avutil.PixelFormat{formatXYZ}, formatsYUV)
	formatsAll = slices.Concat(formatsRGB, formatsGray, formatsYUV, []avutil.PixelFormat{formatXYZ})
)

// selectFormat finds the pixel format. A correct format of the stream does not change.
//
// Parameters:
//   - profile: the profile of the codestream.
//   - scales: the base-2 logarithms of the subsampling. Each plane has two bits for the rows and then two bits for the columns.
//
// The result is false if there is no format.
func (d *decoder) selectFormat(profile uint16, scales uint32) bool {
	formats := formatsAll
	switch {
	case profile == profileCinema2K || profile == profileCinema4K:
		formats = formatsXYZ
	case d.colorSpace == colorRGB:
		formats = formatsRGB
	case d.colorSpace == colorGray:
		formats = formatsGray
	case d.colorSpace == colorYUV:
		formats = formatsYUV
	}
	if d.canUse(d.Stream.PixelFormat, scales) {
		return true
	}
	if i := slices.IndexFunc(formats, func(f avutil.PixelFormat) bool { return d.canUse(f, scales) }); i >= 0 {
		d.Stream.PixelFormat = formats[i]
		return true
	}
	return d.selectSpecial()
}

// canUse tells if a pixel format is correct for the picture.
//
// Parameters:
//   - format: the format.
//   - scales: refer to selectFormat.
func (d *decoder) canUse(format avutil.PixelFormat, scales uint32) bool {
	if format == avutil.PixelNone {
		return false
	}
	f := format.Descriptor()
	if f.Components != d.componentCount || (f.Flags&avutil.PixelPalette != 0) != d.hasPalette {
		return false
	}
	chroma := uint32(f.ChromaShiftY | f.ChromaShiftX<<2)
	want := (chroma<<4 | chroma<<8) & (1<<(4*f.Components) - 1)
	for _, c := range f.Component[:f.Components] {
		if c.Depth < d.depth {
			return false
		}
	}
	return scales == want
}

// selectSpecial finds the pixel format for a picture that has an unusual subsampling or color space.
func (d *decoder) selectSpecial() bool {
	s := d.scales[:d.componentCount]
	isEqual := !slices.ContainsFunc(s, func(v scale) bool { return v != s[0] })
	format := avutil.PixelNone
	switch {
	case len(s) == 4 && d.depth == 8 && !d.hasPalette && s[0] == scale{1, 1} && s[1] == s[0] && s[2] == scale{2, 2} && s[3] == s[2]:
		format = avutil.PixelFormatYUVA420P
		d.channels = [mostComponents]int{0, 1, 2, 3}
	case len(s) == 3 && d.depth == 8 && isEqual:
		format = avutil.PixelFormatRGB24
	case len(s) == 2 && d.depth == 8 && isEqual:
		format = avutil.PixelFormatYA8
	case len(s) == 2 && d.depth == 16 && isEqual:
		format = avutil.PixelFormatYA16LE
	case len(s) == 1 && d.depth == 8:
		format = avutil.PixelFormatGRAY8
	case len(s) == 1 && d.depth == 12:
		format = avutil.PixelFormatGRAY16LE
	default:
		return false
	}
	d.Stream.PixelFormat = format
	return true
}
