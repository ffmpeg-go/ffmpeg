// Headers of VP3 and Theora frames
// Copyright (C) 2003-2004 The FFmpeg project
// Copyright (c) 2008 Michael Niedermayer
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

// Ported to Go from libavcodec/vp3_parser.c and libavcodec/vp3.c in FFmpeg 9.1.

// Package vp3 reads the headers of VP3, VP6 and Theora frames.
package vp3

import (
	"fmt"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/xiph"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

func init() {
	avcodec.RegisterParser(&avcodec.ParserDescriptor{
		Name: "vp3", Codecs: []avcodec.ID{avcodec.Theora, "vp3", "vp6", "vp6f", "vp6a"},
		New: func() avcodec.FrameParser { return parser{} },
	})
}

// parser finds the key frames.
type parser struct{}

// Parse implements [avcodec.FrameParser].
func (parser) Parse(p *avcodec.Parser, stream *avcodec.Parameters, data []byte) ([]byte, int) {
	if len(data) == 0 {
		return data, 0
	}
	mask := byte(0x80)
	if stream.ID == avcodec.Theora {
		mask = 0x40
	}
	p.Picture = avutil.PictureI
	if data[0]&mask != 0 {
		p.Picture = avutil.PictureP
	}
	return data, len(data)
}

// Describe implements [avcodec.Describer]. Only Theora has extradata.
func (parser) Describe(stream *avcodec.Parameters) bool {
	if stream.ID != avcodec.Theora {
		return false
	}
	headers, err := xiph.Split(stream.Extradata, TheoraHeaderSize)
	if err != nil {
		return false
	}
	h, err := ReadTheoraHeader(headers[0])
	if err != nil {
		return false
	}
	stream.Width, stream.Height = h.Width, h.Height
	stream.PixelFormat, stream.SampleAspect, stream.FrameRate = h.PixelFormat, h.Aspect, h.FrameRate
	stream.Color.Override(h.Color)
	return true
}

// TheoraHeaderSize is the size of the first header of a Theora stream.
const TheoraHeaderSize = 42

// TheoraHeader is the contents of the first header of a Theora stream.
type TheoraHeader struct {
	Version       int
	Width, Height int // The size of the visible part of the picture.
	CodedWidth    int
	CodedHeight   int
	FrameRate     avutil.Rational
	Aspect        avutil.Rational // The shape of a pixel, or zero.
	Color         avutil.Color
	PixelFormat   avutil.PixelFormat
}

// ReadTheoraHeader reads the first header of a Theora stream.
//
// Parameters:
//   - header: the header.
func ReadTheoraHeader(header []byte) (h TheoraHeader, err error) {
	incorrect := func(what string) (TheoraHeader, error) {
		return h, fmt.Errorf("the %s of the Theora stream is not correct: %w", what, avutil.ErrInvalidData)
	}
	if len(header) < TheoraHeaderSize-9 || header[0] != 0x80 || string(header[1:7]) != "theora" {
		return incorrect("header")
	}
	r := bitio.NewReader(header[7:])
	h.Version = int(r.Bits(24))
	h.CodedWidth, h.CodedHeight = int(r.Bits(16))<<4, int(r.Bits(16))<<4
	h.Width, h.Height = h.CodedWidth, h.CodedHeight
	x, y := 0, 0
	if h.Version >= 0x030200 {
		h.Width, h.Height = int(r.Bits(24)), int(r.Bits(24))
		x, y = int(r.Bits(8)), int(r.Bits(8))
	}
	if avutil.CheckImageSize(h.Width, h.Height) != nil || h.Width+x > h.CodedWidth || h.Height+y > h.CodedHeight ||
		h.Width+512 < h.CodedWidth || h.Height+512 < h.CodedHeight || h.Width < 18 {
		return incorrect("size")
	}
	if num, den := int32(r.Bits(32)), int32(r.Bits(32)); num < 0 || den < 0 {
		return incorrect("frame rate")
	} else if num != 0 && den != 0 {
		inverse, _ := avutil.Reduce(int64(den), int64(num), 1<<30)
		h.FrameRate = avutil.Rational{Num: inverse.Den, Den: inverse.Num}
	}
	if num, den := int64(r.Bits(24)), int64(r.Bits(24)); num != 0 && den != 0 {
		h.Aspect, _ = avutil.Reduce(num, den, 1<<30)
	}
	if h.Version < 0x030200 {
		r.Skip(5) // The distance between key frames.
	}
	space := r.Bits(8)
	r.Skip(24 + 6) // The bit rate and the quality.
	h.PixelFormat = avutil.PixelFormatYUV420P
	if h.Version >= 0x030200 {
		r.Skip(5) // The distance between key frames.
		formats := [4]avutil.PixelFormat{
			avutil.PixelFormatYUV420P, avutil.PixelNone, avutil.PixelFormatYUV422P, avutil.PixelFormatYUV444P,
		}
		if h.PixelFormat = formats[r.Bits(2)]; h.PixelFormat == avutil.PixelNone {
			return incorrect("pixel format")
		}
	}
	switch space {
	case 1:
		h.Color.Primaries = avutil.PrimariesBT470M
	case 2:
		h.Color.Primaries = avutil.PrimariesBT470BG
	default:
		return h, nil
	}
	h.Color.Space, h.Color.Transfer = avutil.SpaceBT470BG, avutil.TransferBT709
	return h, nil
}
