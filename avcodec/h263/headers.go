// H.263 headers
// Copyright (c) 2000, 2001 Fabrice Bellard
// Copyright (c) 2002-2010 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libavcodec/ituh263dec.c and libavcodec/h263data.c in FFmpeg 9.1.

package h263

import (
	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// pixelAspects gives the aspect ratio of a pixel for each code.
var pixelAspects = [16]avutil.Rational{
	{Den: 1}, {Num: 1, Den: 1}, {Num: 12, Den: 11}, {Num: 10, Den: 11}, {Num: 16, Den: 11}, {Num: 40, Den: 33},
	{Den: 1}, {Den: 1}, {Den: 1}, {Den: 1}, {Den: 1}, {Den: 1}, {Den: 1}, {Den: 1}, {Den: 1}, {Den: 1},
}

// Aspect returns the aspect ratio of a pixel for a code. The width is zero if the code is not known.
//
// Parameters:
//   - code: the code, less than 16.
func Aspect(code int) avutil.Rational { return pixelAspects[code] }

// customAspect is the code for an aspect ratio that comes after the code.
const customAspect = 15

// WriteAspect writes the field that [ReadAspect] reads.
//
// Parameters:
//   - w: the header.
//   - aspect: the aspect ratio. Its values must not be larger than 255. If it is not known, the pixels are square.
func WriteAspect(w *bitio.Writer, aspect avutil.Rational) {
	if aspect.Num == 0 || aspect.Den == 0 {
		aspect = avutil.Rational{Num: 1, Den: 1}
	}
	for code, known := range pixelAspects[:6] {
		if known.Num != 0 && known.Compare(aspect) == 0 {
			w.Bits(4, uint32(code))
			return
		}
	}
	w.Bits(4, customAspect)
	w.Bits(8, uint32(aspect.Num))
	w.Bits(8, uint32(aspect.Den))
}

// ReadAspect reads the aspect ratio of a pixel. MPEG-4 video has the same field.
//
// Parameters:
//   - r: the header.
func ReadAspect(r *bitio.Reader) avutil.Rational { return readAspect(r, r.Bits(4)) }

// readAspect returns the aspect ratio of a pixel for a code.
//
// Parameters:
//   - r: the header. It contains the aspect ratio if the code does not give it.
//   - code: the code.
func readAspect(r *bitio.Reader, code uint32) avutil.Rational {
	if code == customAspect {
		return avutil.Rational{Num: int(r.Bits(8)), Den: int(r.Bits(8))}
	}
	return pixelAspects[code]
}

// sizes gives the width and the height of a picture for each code.
var sizes = [8][2]int{1: {128, 96}, 2: {176, 144}, 3: {352, 288}, 4: {704, 576}, 5: {1408, 1152}}

// Size returns the size of a picture for a code. It is zero if the code has no size.
//
// Parameters:
//   - code: the code, less than 8.
func Size(code int) (width, height int) { return sizes[code][0], sizes[code][1] }

// SizeCode returns the code for the size of a picture. The result is zero if the size does not have a code.
//
// Parameters:
//   - width, height: the size.
func SizeCode(width, height int) int {
	for code := 1; code < len(sizes); code++ {
		if width > 0 && sizes[code] == [2]int{width, height} {
			return code
		}
	}
	return 0
}

// usualRate is the frame rate of a stream that does not give one.
var usualRate = avutil.Rational{Num: 30000, Den: 1001}

// readPicture finds the format of the stream in the header of a picture. The result is false if the header does not
// contain it.
//
// Parameters:
//   - stream: the format of the stream.
//   - data: the picture.
func readPicture(stream *avcodec.Parameters, data []byte) bool {
	const (
		customSize = 6
		extended   = 7
		fullHeader = 1 // The extended header contains the format.
	)
	r := bitio.NewReader(data)
	for r.Peek(22) != 0x20 {
		if r.Skip(8); r.Left() < 24 {
			return false
		}
	}
	r.Skip(22 + 8)
	if r.Bits(2) != 2 {
		return false
	}
	r.Skip(3)
	format := r.Bits(3)
	if format < customSize {
		if format == 0 {
			return false
		}
		stream.Width, stream.Height = sizes[format][0], sizes[format][1]
		stream.SampleAspect, stream.FrameRate = pixelAspects[2], usualRate
		return true
	}

	if r.Bits(3) != fullHeader {
		return false
	}
	format = r.Bits(3)
	hasRate := r.Flag()
	r.Skip(14 + 10)
	if format == customSize {
		code := r.Bits(4)
		stream.Width = 4 * int(r.Bits(9)+1)
		r.Skip(1)
		stream.Height = 4 * int(r.Bits(9))
		stream.SampleAspect = readAspect(&r, code)
	} else {
		stream.Width, stream.Height = sizes[format][0], sizes[format][1]
		stream.SampleAspect = pixelAspects[2]
	}
	stream.FrameRate = usualRate
	if hasRate {
		units := 1000 + int(r.Bits(1))
		units *= int(r.Bits(7))
		if units == 0 {
			return false
		}
		stream.FrameRate, _ = avutil.Reduce(1800000, int64(units), 1<<30)
	}
	return stream.Width > 0 && stream.Height > 0
}
