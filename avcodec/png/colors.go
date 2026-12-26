// PNG image format
// Copyright (c) 2003 Fabrice Bellard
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

// Ported to Go from libavcodec/pngdec.c in FFmpeg 9.1.

package png

import (
	"fmt"
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// colors is the information about the colors. If there is more than one description, the first one in this list has priority.
type colors struct {
	code        *colorCode                // The chunk cICP.
	profile     *avcodec.FrameICCProfile  // The chunk iCCP.
	standard    bool                      // The chunk sRGB.
	primaries   *avutil.Gamut             // The chunk cHRM.
	gamma       int                       // The chunk gAMA: the exponent multiplied by 100000, or zero.
	light       *avcodec.ContentLight     // The chunk cLLI.
	mastering   *avcodec.MasteringDisplay // The chunk mDCV.
	significant int                       // The number of bits with information, or zero if it is not known.
}

// colorCode contains the codes of ITU-T H.273.
type colorCode struct{ primaries, transfer, matrix, fullRange uint8 }

// reset removes the information that applies to only one packet.
func (c *colors) reset() { c.code, c.profile, c.standard, c.primaries = nil, nil, false, nil }

// readChunk reads a chunk about the colors. It ignores other chunks.
//
// Parameters:
//   - tag: the name of the chunk.
//   - r: the contents.
//   - metadata: the metadata of the picture.
func (c *colors) readChunk(tag string, r *bitio.Bytes, metadata *avutil.Dict) (err error) {
	switch tag {
	case "cICP":
		c.code = &colorCode{r.Byte(), r.Byte(), r.Byte(), r.Byte()}
	case "sRGB":
		c.standard = true
	case "iCCP":
		return c.readProfile(r)
	case "cHRM":
		point := func() avutil.Chromaticity {
			const unit = 100000
			x, y := int(int32(r.Big32())), int(int32(r.Big32()))
			return avutil.Chromaticity{X: avutil.Rational{Num: x, Den: unit}, Y: avutil.Rational{Num: y, Den: unit}}
		}
		c.primaries = &avutil.Gamut{White: point(), Red: point(), Green: point(), Blue: point()}
	case "gAMA":
		c.gamma = int(int32(r.Big32()))
		metadata.Set("gamma", fmt.Sprintf("%d/100000", c.gamma))
	case "cLLi", "cLLI":
		if r.Left() == 8 {
			const unit = 10000
			c.light = &avcodec.ContentLight{Max: r.Big32() / unit, MaxAverage: r.Big32() / unit}
		}
	case "mDCv", "mDCV":
		if r.Left() == 24 {
			c.mastering = readMastering(r)
		}
	}
	return nil
}

// readMastering reads the chunk mDCV.
//
// Parameters:
//   - r: the contents.
func readMastering(r *bitio.Bytes) *avcodec.MasteringDisplay {
	const colorUnit, lightUnit = 50000, 10000
	point := func() [2]avcodec.SideRational {
		return [2]avcodec.SideRational{{Num: int32(r.Big16()), Den: colorUnit}, {Num: int32(r.Big16()), Den: colorUnit}}
	}
	return &avcodec.MasteringDisplay{
		HasPrimaries: 1, Primaries: [3][2]avcodec.SideRational{point(), point(), point()}, WhitePoint: point(),
		HasLuminance: 1,
		MaxLuminance: avcodec.SideRational{Num: int32(r.Big32()), Den: lightUnit},
		MinLuminance: avcodec.SideRational{Num: int32(r.Big32()), Den: lightUnit},
	}
}

// readProfile reads the chunk iCCP.
//
// Parameters:
//   - r: the contents.
func (c *colors) readProfile(r *bitio.Bytes) error {
	const longestName = 79
	size := slices.Index(r.Rest(), 0)
	if size < 0 {
		size = r.Left()
	}
	if size > longestName {
		return picture.Invalid("name of a color profile")
	}
	name := string(r.Next(size))
	r.Skip(1)
	if r.Byte() != 0 {
		return picture.Invalid("compression of a color profile")
	}
	data, err := decompress(r.Rest())
	if err != nil {
		return err
	}
	c.profile = &avcodec.FrameICCProfile{Name: name, Data: string(data)}
	return nil
}

// describe gives a frame and a stream the properties of the colors.
//
// Parameters:
//   - s: the stream.
//   - f: the frame.
//   - transparent: the file has transparent colors. Then the number of significant bits does not apply.
func (c *colors) describe(s *avcodec.Parameters, f *avutil.Frame, transparent bool) {
	const mostPrimaries, mostTransfer = 22, 18 // FFmpeg ignores larger codes.
	color := &s.Color
	color.Space, color.Range = avutil.SpaceRGB, avutil.RangeFull
	switch {
	case c.code != nil:
		if c.code.primaries <= mostPrimaries {
			color.Primaries = avutil.FromColorCode[avutil.ColorPrimaries](int(c.code.primaries))
		}
		if c.code.transfer <= mostTransfer {
			color.Transfer = avutil.FromColorCode[avutil.ColorTransfer](int(c.code.transfer))
		}
		switch c.code.fullRange {
		case 0:
			color.Range = avutil.RangeLimited
		case 1:
		default:
			color.Range = avutil.RangeUnknown
		}
	case c.profile != nil:
		f.SideData = append(f.SideData, *c.profile)
	case c.standard:
		color.Primaries, color.Transfer = avutil.PrimariesBT709, avutil.TransferIEC6196621
	case c.primaries != nil:
		if p := c.primaries.Primaries(); p != avutil.PrimariesUnspecified {
			color.Primaries = p
		}
	}
	if c.code == nil && c.profile == nil && !c.standard {
		for transfer, gamma := range gammas {
			if c.gamma > gamma-100 && c.gamma < gamma+100 {
				color.Transfer = transfer
			}
		}
	}
	f.Color = *color
	if !transparent && c.significant > 0 {
		s.BitsPerRawSample = c.significant
	}
	if c.light != nil {
		f.SideData = append(f.SideData, avcodec.FrameContentLight{ContentLight: *c.light})
	}
	if c.mastering != nil {
		f.SideData = append(f.SideData, avcodec.FrameMasteringDisplay{MasteringDisplay: *c.mastering})
	}
}

// gammas gives the value of the chunk gAMA for the transfer functions that are a power function.
var gammas = map[avutil.ColorTransfer]int{
	avutil.TransferGamma22: 45455, avutil.TransferGamma28: 35714, avutil.TransferSMPTE428: 38462, avutil.TransferLinear: 100000,
}
