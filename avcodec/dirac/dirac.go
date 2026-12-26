// Dirac sequence headers
// Copyright (C) 2007 Marco Gerards <marco@gnu.org>
// Copyright (C) 2009 David Conrad
// Copyright (C) 2011 Jordi Ortiz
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

// Ported to Go from libavcodec/dirac.c in FFmpeg 9.1.

// Package dirac reads the headers of Dirac and VC-2 streams.
package dirac

import (
	"fmt"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// ID identifies the codec.
const ID avcodec.ID = "dirac"

// SequenceHeader describes a video sequence.
type SequenceHeader struct {
	Major, Minor    int // The version of the format.
	Profile, Level  int
	Width, Height   int
	Interlaced      bool
	TopFieldFirst   bool
	FrameRate       avutil.Rational
	Aspect          avutil.Rational // The shape of a pixel.
	CleanWidth      int             // The size and the position of the part that a program must show.
	CleanHeight     int
	CleanLeft       int
	CleanTop        int
	BitDepth        int
	PixelFormat     avutil.PixelFormat
	Color           avutil.Color
	chroma          uint8 // 0 is 4:4:4, 1 is 4:2:2, and 2 is 4:2:0.
	rate, shape     uint8 // The positions in the tables of frame rates and pixel shapes.
	depth, standard uint8 // The positions in the tables of depths and color standards.
}

// preset contains the usual values of a video format.
type preset struct {
	width, height                      int
	chroma                             uint8
	interlaced, topFirst               bool
	rate, shape                        uint8
	cleanWidth, cleanHeight, cleanLeft int
	depth, standard                    uint8
}

// presets lists the video formats of the standard.
var presets = [...]preset{
	{640, 480, 2, false, false, 1, 1, 640, 480, 0, 1, 0},
	{176, 120, 2, false, false, 9, 2, 176, 120, 0, 1, 1},
	{176, 144, 2, false, true, 10, 3, 176, 144, 0, 1, 2},
	{352, 240, 2, false, false, 9, 2, 352, 240, 0, 1, 1},
	{352, 288, 2, false, true, 10, 3, 352, 288, 0, 1, 2},
	{704, 480, 2, false, false, 9, 2, 704, 480, 0, 1, 1},
	{704, 576, 2, false, true, 10, 3, 704, 576, 0, 1, 2},
	{720, 480, 1, true, false, 4, 2, 704, 480, 8, 3, 1},
	{720, 576, 1, true, true, 3, 3, 704, 576, 8, 3, 2},
	{1280, 720, 1, false, true, 7, 1, 1280, 720, 0, 3, 3},
	{1280, 720, 1, false, true, 6, 1, 1280, 720, 0, 3, 3},
	{1920, 1080, 1, true, true, 4, 1, 1920, 1080, 0, 3, 3},
	{1920, 1080, 1, true, true, 3, 1, 1920, 1080, 0, 3, 3},
	{1920, 1080, 1, false, true, 7, 1, 1920, 1080, 0, 3, 3},
	{1920, 1080, 1, false, true, 6, 1, 1920, 1080, 0, 3, 3},
	{2048, 1080, 0, false, true, 2, 1, 2048, 1080, 0, 4, 4},
	{4096, 2160, 0, false, true, 2, 1, 4096, 2160, 0, 4, 4},
	{3840, 2160, 1, false, true, 7, 1, 3840, 2160, 0, 3, 3},
	{3840, 2160, 1, false, true, 6, 1, 3840, 2160, 0, 3, 3},
	{7680, 4320, 1, false, true, 7, 1, 3840, 2160, 0, 3, 3},
	{7680, 4320, 1, false, true, 6, 1, 3840, 2160, 0, 3, 3},
}

// rates lists the frame rates of the standard. The first entry is not used.
var rates = [...]avutil.Rational{
	{}, {Num: 24000, Den: 1001}, {Num: 24, Den: 1}, {Num: 25, Den: 1}, {Num: 30000, Den: 1001}, {Num: 30, Den: 1},
	{Num: 50, Den: 1}, {Num: 60000, Den: 1001}, {Num: 60, Den: 1}, {Num: 15000, Den: 1001}, {Num: 25, Den: 2},
}

// shapes lists the shapes of the pixels of the standard. The first entry is not used.
var shapes = [...]avutil.Rational{
	{}, {Num: 1, Den: 1}, {Num: 10, Den: 11}, {Num: 12, Den: 11}, {Num: 40, Den: 33}, {Num: 16, Den: 11}, {Num: 4, Den: 3},
}

// depths lists the numbers of bits for each value of the standard. The first entry is not used. The second one is for
// the full range of values.
var depths = [...]int{0, 8, 8, 10, 12}

// standards lists the color properties of the standard.
var standards = [...]avutil.Color{
	{Primaries: avutil.PrimariesBT709, Space: avutil.SpaceBT709, Transfer: avutil.TransferBT709},
	{Primaries: avutil.PrimariesSMPTE170M, Space: avutil.SpaceBT470BG, Transfer: avutil.TransferBT709},
	{Primaries: avutil.PrimariesBT470BG, Space: avutil.SpaceBT470BG, Transfer: avutil.TransferBT709},
	{Primaries: avutil.PrimariesBT709, Space: avutil.SpaceBT709, Transfer: avutil.TransferBT709},
	{Primaries: avutil.PrimariesBT709, Space: avutil.SpaceBT709}, // Digital cinema.
}

// formats lists the pixel formats for each type of chroma, with 8, 10 and 12 bits.
var formats = [3][3]avutil.PixelFormat{
	{avutil.PixelFormatYUV444P, avutil.PixelFormatYUV444P10LE, avutil.PixelFormatYUV444P12LE},
	{avutil.PixelFormatYUV422P, avutil.PixelFormatYUV422P10LE, avutil.PixelFormatYUV422P12LE},
	{avutil.PixelFormatYUV420P, avutil.PixelFormatYUV420P10LE, avutil.PixelFormatYUV420P12LE},
}

// headerReader reads the numbers of a header.
type headerReader struct{ bitio.Reader }

// number reads a number that has a variable size. Before each bit of the number there is a zero bit. A one bit is after
// the last bit. The result is the largest number if the size is not correct.
func (r *headerReader) number() uint32 {
	value := uint32(1)
	for !r.Flag() {
		if value >= 1<<31 || r.Left() <= 0 {
			return 1<<32 - 1
		}
		value = value<<1 | r.Bit()
	}
	return value - 1
}

// index reads a position in a table. It stays in 8 bits, as in the C version.
//
// Parameters:
//   - present: the value if the header does not change it.
func (r *headerReader) index(present uint8) uint8 {
	if r.Flag() {
		return uint8(r.number())
	}
	return present
}

// ReadSequenceHeader reads the header of a sequence. It does not include the header of the data unit.
//
// Parameters:
//   - data: the header.
func ReadSequenceHeader(data []byte) (h SequenceHeader, err error) {
	r := headerReader{bitio.NewReader(data)}
	h.Major, h.Minor = int(r.number()), int(r.number())
	h.Profile, h.Level = int(r.number()), int(r.number())
	format := r.number()
	if format >= uint32(len(presets)) {
		return h, incorrect("video format")
	}
	p := presets[format]
	h.Width, h.Height, h.chroma = p.width, p.height, p.chroma
	h.Interlaced, h.TopFieldFirst, h.rate, h.shape = p.interlaced, p.topFirst, p.rate, p.shape
	h.CleanWidth, h.CleanHeight, h.CleanLeft = p.cleanWidth, p.cleanHeight, p.cleanLeft
	h.depth, h.standard = p.depth, p.standard
	if err := h.readSource(&r); err != nil {
		return h, err
	}
	if r.number() != 0 {
		return h, incorrect("picture coding mode")
	}
	return h, nil
}

// incorrect returns an error for a field.
//
// Parameters:
//   - field: the name of the field.
func incorrect(field string) error {
	return fmt.Errorf("the %s of the Dirac stream is not correct: %w", field, avutil.ErrInvalidData)
}

// readSource reads the changes to the usual values.
//
// Parameters:
//   - r: the header.
func (h *SequenceHeader) readSource(r *headerReader) error {
	if r.Flag() {
		h.Width, h.Height = int(r.number()), int(r.number())
	}
	if h.chroma = r.index(h.chroma); h.chroma > 2 {
		return incorrect("chroma format")
	}
	if r.Flag() {
		scan := uint8(r.number())
		if scan > 1 {
			return incorrect("scan format")
		}
		h.Interlaced = scan == 1
	}
	if h.rate = r.index(h.rate); int(h.rate) >= len(rates) {
		return incorrect("frame rate")
	}
	if h.FrameRate = rates[h.rate]; h.rate == 0 {
		h.FrameRate = avutil.Rational{Num: int(int32(r.number())), Den: int(int32(r.number()))}
	}
	if h.shape = r.index(h.shape); int(h.shape) >= len(shapes) {
		return incorrect("shape of the pixels")
	}
	if h.Aspect = shapes[h.shape]; h.shape == 0 {
		h.Aspect = avutil.Rational{Num: int(int32(r.number())), Den: int(int32(r.number()))}
	}
	if r.Flag() {
		for _, field := range []*int{&h.CleanWidth, &h.CleanHeight, &h.CleanLeft, &h.CleanTop} {
			*field = int(uint16(r.number()))
		}
	}
	if err := h.readDepth(r); err != nil {
		return err
	}
	return h.readColor(r)
}

// readDepth reads the range of the values and selects the pixel format.
//
// Parameters:
//   - r: the header.
func (h *SequenceHeader) readDepth(r *headerReader) error {
	if h.depth = r.index(h.depth); int(h.depth) >= len(depths) || h.depth == 0 {
		// FFmpeg reads the limits of a special range, but it does not support this range.
		return incorrect("range of values")
	}
	h.BitDepth = depths[h.depth]
	h.Color.Range = avutil.RangeLimited
	if h.depth == 1 {
		h.Color.Range = avutil.RangeFull
	}
	h.PixelFormat = formats[h.chroma][max(h.depth, 2)-2]
	if d := h.PixelFormat.Descriptor(); bits.TrailingZeros(uint(h.Width)) < d.ChromaShiftX ||
		bits.TrailingZeros(uint(h.Height)) < d.ChromaShiftY {
		return incorrect("size")
	}
	return nil
}

// readColor reads the color properties.
//
// Parameters:
//   - r: the header.
func (h *SequenceHeader) readColor(r *headerReader) error {
	changed := r.Flag()
	if changed {
		if h.standard = uint8(r.number()); int(h.standard) >= len(standards) {
			return incorrect("color standard")
		}
	}
	standard, full := standards[h.standard], h.Color.Range
	h.Color = standard
	h.Color.Range = full
	if !changed || h.standard != 0 {
		return nil
	}
	if r.Flag() {
		if i := r.number(); i < 3 {
			h.Color.Primaries = standards[i].Primaries
		}
	}
	if r.Flag() {
		switch r.number() {
		case 0:
			h.Color.Space = avutil.SpaceBT709
		case 1:
			h.Color.Space = avutil.SpaceBT470BG
		}
	}
	if r.Flag() && r.number() == 0 {
		h.Color.Transfer = avutil.TransferBT709
	}
	return nil
}
