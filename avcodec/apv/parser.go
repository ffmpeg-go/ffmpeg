// Parser for APV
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

// Ported to Go from libavcodec/apv_parser.c in FFmpeg 9.1.

package apv

import (
	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/cbs"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	avcodec.RegisterParser(&avcodec.ParserDescriptor{
		Name: "apv", Codecs: []avcodec.ID{avcodec.APV},
		New: func() avcodec.FrameParser {
			return &parser{stream: cbs.Stream{Codec: new(syntax), Types: []int{UnitPrimaryFrame}}}
		},
	})
}

// formats gives the pixel format for each chroma format, for 10, 12, 14 and 16 bits.
var formats = [mostComponents + 1][4]avutil.PixelFormat{
	chromaGray: {
		avutil.PixelFormatGRAY10LE, avutil.PixelFormatGRAY12LE, avutil.PixelFormatGRAY14LE, avutil.PixelFormatGRAY16LE,
	},
	chroma422: {
		avutil.PixelFormatYUV422P10LE, avutil.PixelFormatYUV422P12LE, avutil.PixelFormatYUV422P14LE, avutil.PixelFormatYUV422P16LE,
	},
	chroma444: {
		avutil.PixelFormatYUV444P10LE, avutil.PixelFormatYUV444P12LE, avutil.PixelFormatYUV444P14LE, avutil.PixelFormatYUV444P16LE,
	},
	chromaAlpha: {
		avutil.PixelFormatYUVA444P10LE, avutil.PixelFormatYUVA444P12LE, avutil.PixelNone, avutil.PixelFormatYUVA444P16LE,
	},
}

// parser finds the access units in an APV stream.
type parser struct {
	avcodec.Combiner
	stream cbs.Stream
	frame  *RawFrame // The last primary frame, or nil.
}

// pixelFormat returns the pixel format of a frame, or [avutil.PixelNone].
func (h *RawFrameInfo) pixelFormat() avutil.PixelFormat {
	if h.BitDepthMinus8%2 != 0 {
		return avutil.PixelNone
	}
	return formats[h.ChromaFormatIDC][h.BitDepthMinus8/2-1]
}

// Parse implements [avcodec.FrameParser].
func (a *parser) Parse(p *avcodec.Parser, stream *avcodec.Parameters, data []byte) ([]byte, int) {
	frame, used := a.Split(p, data, a.findEnd)
	if len(frame) == 0 {
		return nil, used
	}
	units, err := a.stream.Read(frame, false)
	if err != nil {
		return frame, used
	}
	p.Key, p.Picture = avcodec.KeyYes, avutil.PictureI
	p.Structure = avcodec.StructureFrame
	for _, u := range units {
		h, ok := u.Content.(*RawFrame)
		if !ok || h.pixelFormat() == avutil.PixelNone {
			continue
		}
		a.frame = h
		p.Width, p.Height, p.Format = h.FrameWidth, h.FrameHeight, h.pixelFormat()
		stream.Profile, stream.Level = avcodec.KnownGrade(h.ProfileIDC), avcodec.KnownGrade(h.LevelIDC)
		stream.Color = avutil.Color{
			Primaries: avutil.KnownColor[avutil.ColorPrimaries](h.ColorPrimaries),
			Transfer:  avutil.KnownColor[avutil.ColorTransfer](h.TransferCharacteristics),
			Space:     avutil.KnownColor[avutil.ColorSpace](h.MatrixCoefficients),
			Range:     avutil.RangeLimited,
			Location:  avutil.ChromaTopleft,
		}
		if h.FullRangeFlag {
			stream.Color.Range = avutil.RangeFull
		}
		break
	}
	return frame, used
}

// Describe implements [avcodec.Describer].
func (a *parser) Describe(stream *avcodec.Parameters) bool {
	if a.frame == nil {
		return false
	}
	stream.Width, stream.Height, stream.PixelFormat = a.frame.FrameWidth, a.frame.FrameHeight, a.frame.pixelFormat()
	stream.SampleAspect = avutil.Rational{Num: 1, Den: 1}
	return true
}

// findEnd returns the position of the next signature after the present one, or [avcodec.NotFound].
//
// Parameters:
//   - data: the bytes after those of the last call.
func (a *parser) findEnd(data []byte) int {
	const none = 0xFFFFFFFF
	if len(data) == 0 {
		a.Started, a.State = false, none
		return 0
	}
	for i, b := range data {
		if a.State = a.State<<8 | uint32(b); a.State != Signature {
			continue
		}
		if a.Started {
			a.Started, a.State = false, none
			return i + 1 - signatureBytes
		}
		a.Started = true
	}
	return avcodec.NotFound
}
