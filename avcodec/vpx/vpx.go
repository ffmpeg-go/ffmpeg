// Headers of VP8 and VP9 frames
// Copyright (C) 2008 Michael Niedermayer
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

// Ported to Go from libavcodec/vp8_parser.c and libavcodec/vp9_parser.c in FFmpeg 9.1.

// Package vpx reads the headers of VP8 and VP9 frames.
package vpx

import (
	"encoding/binary"

	"github.com/ffmpeg-go/ffmpeg/avcodec"
	"github.com/ffmpeg-go/ffmpeg/avutil"
	"github.com/ffmpeg-go/ffmpeg/internal/bitio"
)

func init() {
	avcodec.RegisterParser(&avcodec.ParserDescriptor{
		Name: "vp8", Codecs: []avcodec.ID{avcodec.VP8}, New: func() avcodec.FrameParser { return &vp8{} },
	})
	avcodec.RegisterParser(&avcodec.ParserDescriptor{
		Name: "vp9", Codecs: []avcodec.ID{avcodec.VP9}, New: func() avcodec.FrameParser { return &vp9{} },
	})
}

// size is the size of the last key frame.
type size struct{ width, height int }

// vp8 reads the headers of VP8 frames.
type vp8 struct {
	last  size
	color avutil.Color
}

// setKey records the type of a frame.
//
// Parameters:
//   - p: the parser.
//   - key: true for a key frame.
func setKey(p *avcodec.Parser, key bool) {
	p.Key, p.Picture = avcodec.KeyNo, avutil.PictureP
	if key {
		p.Key, p.Picture = avcodec.KeyYes, avutil.PictureI
	}
}

// Parse implements [avcodec.FrameParser].
func (v *vp8) Parse(p *avcodec.Parser, stream *avcodec.Parameters, data []byte) ([]byte, int) {
	if len(data) < 3 {
		return data, len(data)
	}
	profile := int(data[0]>>1) & 7
	if profile > 3 {
		return data, len(data)
	}
	stream.Profile = avcodec.KnownGrade(profile)
	setKey(p, data[0]&1 == 0)
	p.Format = avutil.PixelFormatYUV420P
	p.Order, p.Structure = avcodec.FieldProgressive, avcodec.StructureFrame
	if p.Key == avcodec.KeyYes && len(data) >= 10 && string(data[3:6]) == "\x9D\x01\x2A" {
		p.Width = int(binary.LittleEndian.Uint16(data[6:]) & 0x3FFF)
		p.Height = int(binary.LittleEndian.Uint16(data[8:]) & 0x3FFF)
		p.CodedWidth, p.CodedHeight = (p.Width+15)&^15, (p.Height+15)&^15
		v.last = size{p.Width, p.Height}
		if len(data) >= 12 {
			v.color = vp8Color(data[10], data[11])
		}
	}
	return data, len(data)
}

// Describe implements [avcodec.Describer].
func (v *vp8) Describe(stream *avcodec.Parameters) bool {
	if v.last.width == 0 {
		return false
	}
	stream.Width, stream.Height = v.last.width, v.last.height
	stream.PixelFormat = avutil.PixelFormatYUV420P
	stream.Color.Override(v.color)
	return true
}

// vp8Color reads the color properties. They are the first two bits of an arithmetic code with equal probabilities.
//
// Parameters:
//   - first, second: the first two bytes of the code.
func vp8Color(first, second byte) avutil.Color {
	c := avutil.Color{Space: avutil.SpaceBT470BG, Range: avutil.RangeLimited}
	full := first >= 64
	if first >= 128 {
		c.Space = avutil.SpaceUnspecified
		full = int(first-128)*2+int(second>>7) >= 127
	}
	if full {
		c.Range = avutil.RangeFull
	}
	return c
}

// vp9 reads the headers of VP9 frames.
type vp9 struct {
	last   size
	format avutil.PixelFormat
	color  avutil.Color
}

// Parse implements [avcodec.FrameParser].
func (v *vp9) Parse(p *avcodec.Parser, stream *avcodec.Parameters, data []byte) ([]byte, int) {
	if len(data) == 0 {
		return data, 0
	}
	r := bitio.NewReader(data)
	r.Skip(2) // The marker.
	profile := int(r.Bit())
	if profile |= int(r.Bit()) << 1; profile == 3 {
		profile += int(r.Bit())
	}
	if profile > 3 {
		return data, len(data)
	}
	stream.Profile = avcodec.KnownGrade(profile)
	if shown := r.Flag(); shown { // The packet only shows a frame that the decoder has.
		setKey(p, false)
		return data, len(data)
	}
	key := !r.Flag()
	setKey(p, key)
	r.Skip(2) // The visibility and the resistance to errors.
	if key && r.Bits(24) == 0x498342 {
		v.readFormat(&r, profile)
	}
	return data, len(data)
}

// vp9Formats lists the pixel formats for the numbers of bits, and for the vertical and horizontal subsampling.
var vp9Formats = [3][2][2]avutil.PixelFormat{
	{{avutil.PixelFormatYUV444P, avutil.PixelFormatYUV422P}, {avutil.PixelFormatYUV440P, avutil.PixelFormatYUV420P}},
	{{avutil.PixelFormatYUV444P10LE, avutil.PixelFormatYUV422P10LE}, {avutil.PixelFormatYUV440P10LE, avutil.PixelFormatYUV420P10LE}},
	{{avutil.PixelFormatYUV444P12LE, avutil.PixelFormatYUV422P12LE}, {avutil.PixelFormatYUV440P12LE, avutil.PixelFormatYUV420P12LE}},
}

// readFormat reads the format and the size of the frames in the header of a key frame.
//
// Parameters:
//   - r: the header after the synchronization code.
//   - profile: the profile.
func (v *vp9) readFormat(r *bitio.Reader, profile int) {
	depth := 0
	if profile > 1 {
		depth = 1 + int(r.Bit())
	}
	// The value 3 is the reserved value of the standard for color properties.
	spaces := [8]avutil.ColorSpace{
		avutil.SpaceUnspecified, avutil.SpaceBT470BG, avutil.SpaceBT709, avutil.SpaceSMPTE170M,
		avutil.SpaceSMPTE240M, avutil.SpaceBT2020NCL, 3, avutil.SpaceRGB,
	}
	odd := profile&1 != 0
	color := avutil.Color{Space: spaces[r.Bits(3)], Range: avutil.RangeFull}
	var format avutil.PixelFormat
	if color.Space == avutil.SpaceRGB {
		if !odd || r.Flag() {
			return // The header is not correct.
		}
		format = [3]avutil.PixelFormat{avutil.PixelFormatGBRP, avutil.PixelFormatGBRP10LE, avutil.PixelFormatGBRP12LE}[depth]
	} else {
		if !r.Flag() {
			color.Range = avutil.RangeLimited
		}
		format = vp9Formats[depth][1][1]
		if odd {
			horizontal, vertical := r.Bit(), r.Bit()
			if horizontal&vertical != 0 || r.Flag() {
				return // The header is not correct.
			}
			format = vp9Formats[depth][vertical][horizontal]
		}
	}
	v.color, v.format = color, format
	v.last = size{int(r.Bits(16)) + 1, int(r.Bits(16)) + 1}
}

// Describe implements [avcodec.Describer].
func (v *vp9) Describe(stream *avcodec.Parameters) bool {
	if v.last.width == 0 {
		return false
	}
	stream.Width, stream.Height = v.last.width, v.last.height
	stream.PixelFormat = v.format
	stream.Color.Override(v.color)
	return true
}
