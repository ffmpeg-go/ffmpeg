// Headers of the MPEG-4 profile for studios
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

// Ported to Go from libavcodec/mpeg4videodec.c in FFmpeg 9.1.

package mpeg4video

import (
	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/h263"
	"github.com/avsuite-go/ffmpeg/avcodec/mpegtables"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// profileStudio is the profile for studios. Its headers have a different syntax.
const profileStudio = 14

// next moves the reader to the next start code. The headers of the profile for studios need it.
//
// Parameters:
//   - r: the header.
func next(r *bitio.Reader) {
	for r.Align(); r.Left() >= 24 && r.Peek(24) != 1; {
		r.Skip(8)
	}
}

// readStudioLayer reads the header of a layer in the profile for studios.
//
// Parameters:
//   - stream: the format of the stream.
//   - r: the header.
func (h *Headers) readStudioLayer(stream *avcodec.Parameters, r *bitio.Reader) error {
	const chroma420, chroma422 = 1, 2
	l := &h.Layer
	r.Skip(4)
	l.Shape = int(r.Bits(2))
	r.Skip(5)
	if l.Shape != ShapeRectangle {
		return unsupported("a shape that is not a rectangle")
	}
	isRGB, chroma := r.Flag(), r.Bits(2)
	if chroma <= chroma420 || isRGB && chroma == chroma422 {
		return invalid("chroma format")
	}
	if r.Bits(4) != 10 {
		return unsupported("this bit depth")
	}
	stream.BitsPerRawSample, l.IsRGB = 10, isRGB
	switch {
	case isRGB:
		stream.PixelFormat = avutil.PixelFormatGBRP10LE
	case chroma == chroma422:
		stream.PixelFormat = avutil.PixelFormatYUV422P10LE
	default:
		stream.PixelFormat = avutil.PixelFormatYUV444P10LE
	}
	h.readSize(r, 14)
	stream.SampleAspect = h263.ReadAspect(r)
	r.Skip(4 + 3*16 + 3 + 12 + 16) // The frame rate, the bit rate and the model of the buffer.
	h.LowDelay = r.Flag()
	l.HasMatrices = r.Flag()
	next(r)
	l.readExtension(r)
	return nil
}

// readStudioPicture reads the header of a picture in the profile for studios.
//
// Parameters:
//   - stream: the format of the stream.
//   - r: the header.
func (h *Headers) readStudioPicture(stream *avcodec.Parameters, r *bitio.Reader) error {
	if stream.BitsPerRawSample == 0 {
		return invalid("no layer header")
	}
	h.pictures++
	if r.Left() <= 32 {
		return nil
	}
	p := &h.PictureHeader
	r.Skip(4*17 + 4 + 12) // The time code and the number of the picture.
	p.Type = pictureTypes[r.Bits(2)]
	if r.Flag() {
		r.Skip(3) // The fields.
	}
	if p.Type == avutil.PictureI {
		r.Skip(1)
	}
	if h.Shape != ShapeBinaryOnly {
		p.AlternateScan = r.Flag()
		r.Skip(1)
		p.LevelPrecision, p.MeanPrecision = int(r.Bits(2)), int(r.Bits(2))
		p.IsNonlinear = r.Flag()
	}
	h.setUsualMatrices()
	next(r)
	h.readExtension(r)
	return nil
}

// readExtension reads the matrices that can come after a header. If the matrices are not complete, the function does not change
// those that remain.
//
// Parameters:
//   - r: the position of a start code.
func (l *Layer) readExtension(r *bitio.Reader) {
	const matrixExtension, matrixSize = 3, 64 * 8
	if r.Peek(32) != codeExtension {
		return
	}
	r.Skip(32)
	if r.Bits(4) != matrixExtension {
		return
	}
	for _, matrices := range [][]*Matrix{{&l.Intra, &l.ChromaIntra}, nil, {&l.ChromaIntra}, nil} {
		if !r.Flag() {
			continue
		}
		if r.Left() < matrixSize {
			return
		}
		for _, at := range mpegtables.ZigzagOrder {
			v := uint16(r.Bits(8))
			for _, m := range matrices {
				m[at] = v
			}
		}
	}
	next(r)
}
