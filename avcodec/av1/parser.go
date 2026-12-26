// Parser for AV1
// Copyright (C) 2018 James Almer <jamrial@gmail.com>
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

// Ported to Go from libavcodec/av1_parser.c and libavcodec/av1dec.c in FFmpeg 9.1.

package av1

import (
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/cbs"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	avcodec.RegisterParser(&avcodec.ParserDescriptor{
		Name: "av1", Codecs: []avcodec.ID{avcodec.AV1}, New: func() avcodec.FrameParser {
			return &parser{newStream(SequenceHeader, TemporalDelimiter, FrameHeader, TileGroup, Frame, RedundantFrameHeader), false}
		},
	})
}

// stream reads the units of one stream.
type stream struct {
	cbs.Stream
	syntax *syntax
}

// newStream makes a stream.
//
// Parameters:
//   - types: the types of the units for which the program needs the elements.
func newStream(types ...UnitType) stream {
	s := stream{syntax: new(syntax)}
	s.Codec = s.syntax
	for _, t := range types {
		s.Types = append(s.Types, int(t))
	}
	return s
}

// parser reads the properties of each frame. It does not divide a stream, because each packet has one full temporal unit.
type parser struct {
	stream
	hasExtradata bool // The parser already read the extradata.
}

// Parse implements [avcodec.FrameParser].
func (a *parser) Parse(p *avcodec.Parser, stream *avcodec.Parameters, data []byte) ([]byte, int) {
	p.Key, p.Picture, p.Structure = avcodec.KeyUnknown, avutil.PictureUnknown, avcodec.StructureUnknown
	if len(stream.Extradata) > 0 && !a.hasExtradata {
		a.hasExtradata = true
		a.Read(stream.Extradata, true) // The packets can contain a correct header. Thus an error is not important.
	}
	units, err := a.Read(data, false)
	sequence := a.syntax.sequence
	if err != nil || sequence == nil {
		return data, len(data)
	}
	for _, u := range units {
		o, _ := u.Content.(*OBU)
		if o == nil || o.FrameHeader == nil || UnitType(u.Type) == RedundantFrameHeader || o.Header.SpatialID > 0 {
			continue
		}
		if h := o.FrameHeader; h.ShowFrame || h.ShowExistingFrame {
			describeFrame(p, stream, h)
		}
	}
	color := &sequence.ColorConfig
	if p.Format = color.pixelFormat(); color.isSRGB() && !color.SubsamplingX && !color.SubsamplingY {
		p.Format = [...]avutil.PixelFormat{
			avutil.PixelFormatGBRP, avutil.PixelFormatGBRP10LE, avutil.PixelFormatGBRP12LE,
		}[color.depthIndex()]
	}
	sequence.describe(stream)
	return data, len(data)
}

// describeFrame sets the properties of a visible frame.
//
// Parameters:
//   - p: the parser.
//   - stream: the format of the stream.
//   - h: the frame header.
func describeFrame(p *avcodec.Parser, stream *avcodec.Parameters, h *RawFrameHeader) {
	p.Width, p.Height = h.FrameWidthMinus1+1, h.FrameHeightMinus1+1
	p.Key = avcodec.KeyNo
	if h.FrameType == frameKey && !h.ShowExistingFrame {
		p.Key = avcodec.KeyYes
	}
	p.Picture = [...]avutil.PictureType{
		frameKey: avutil.PictureI, frameInter: avutil.PictureP, frameIntraOnly: avutil.PictureI, frameSwitch: avutil.PictureSP,
	}[h.FrameType]
	p.Structure = avcodec.StructureFrame
	stream.SampleAspect, _ = avutil.Reduce(
		int64(p.Height)*int64(h.RenderWidthMinus1+1), int64(p.Width)*int64(h.RenderHeightMinus1+1), math.MaxInt32)
}

// Describe implements [avcodec.Describer].
func (a *parser) Describe(stream *avcodec.Parameters) bool {
	h := a.syntax.sequence
	if h == nil {
		return false
	}
	color := stream.Color
	h.describe(stream)
	if !h.ColorConfig.ColorDescriptionPresentFlag {
		stream.Color = color // The decoder of FFmpeg keeps the colors of the container. The parser does not.
	}
	stream.Width, stream.Height = h.MaxFrameWidthMinus1+1, h.MaxFrameHeightMinus1+1
	stream.PixelFormat = h.ColorConfig.pixelFormat() // FFmpeg shows this format for red, green and blue too.
	switch h.ColorConfig.ChromaSamplePosition {
	case cspVertical:
		stream.Color.Location = avutil.ChromaLeft
	case cspColocated:
		stream.Color.Location = avutil.ChromaTopleft
	}
	return true
}

// describe sets the profile, the colors and the frame rate of a stream.
//
// Parameters:
//   - stream: the format of the stream.
func (h *RawSequenceHeader) describe(stream *avcodec.Parameters) {
	stream.Profile, stream.Level = avcodec.KnownGrade(h.SeqProfile), avcodec.KnownGrade(h.SeqLevelIdx[0])
	color := &h.ColorConfig
	stream.Color.Primaries = avutil.FromColorCode[avutil.ColorPrimaries](color.ColorPrimaries)
	stream.Color.Transfer = avutil.FromColorCode[avutil.ColorTransfer](color.TransferCharacteristics)
	stream.Color.Space = avutil.FromColorCode[avutil.ColorSpace](color.MatrixCoefficients)
	stream.Color.Range = avutil.RangeLimited
	if color.ColorRange {
		stream.Color.Range = avutil.RangeFull
	}
	if h.TimingInfoPresentFlag {
		stream.FrameRate = h.TimingInfo.frameRate()
	}
}

// frameRate returns the number of frames in a second. It is 0/1 if the header does not have a usual frame rate.
func (t *RawTimingInfo) frameRate() avutil.Rational {
	units := int64(t.NumUnitsInDisplayTick) * int64(t.NumTicksPerPictureMinus1+1)
	if units <= 0 || units > math.MaxUint32*int64(math.MaxInt32) || t.TimeScale == 0 {
		return avutil.Rational{Den: 1}
	}
	if rate, exact := avutil.Reduce(int64(t.TimeScale), units, math.MaxInt32); exact {
		return rate
	}
	return avutil.Rational{Den: 1}
}

// depthIndex returns 0, 1 or 2 for samples of 8, 10 or 12 bits.
func (h *RawColorConfig) depthIndex() int { return (h.bitDepth() - 8) / 2 }

// pixelFormat returns the format of the decoded frames, without a difference between YUV and the color space sRGB.
func (h *RawColorConfig) pixelFormat() avutil.PixelFormat {
	depth := h.depthIndex()
	switch {
	case h.MonoChrome:
		return [...]avutil.PixelFormat{avutil.PixelFormatGRAY8, avutil.PixelFormatGRAY10LE, avutil.PixelFormatGRAY12LE}[depth]
	case !h.SubsamplingX:
		return [...]avutil.PixelFormat{
			avutil.PixelFormatYUV444P, avutil.PixelFormatYUV444P10LE, avutil.PixelFormatYUV444P12LE,
		}[depth]
	case !h.SubsamplingY:
		return [...]avutil.PixelFormat{
			avutil.PixelFormatYUV422P, avutil.PixelFormatYUV422P10LE, avutil.PixelFormatYUV422P12LE,
		}[depth]
	}
	return [...]avutil.PixelFormat{
		avutil.PixelFormatYUV420P, avutil.PixelFormatYUV420P10LE, avutil.PixelFormatYUV420P12LE,
	}[depth]
}
