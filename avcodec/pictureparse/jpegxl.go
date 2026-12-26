// Parser for JPEG XL pictures
// Copyright (c) 2023 Leo Izen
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

// Ported to Go from libavcodec/jpegxl_parser.c in FFmpeg 9.1.

package pictureparse

import (
	"encoding/binary"
	"errors"
	"math"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/jpegxl"
)

// jpegXL finds the end of a JPEG XL picture. A codestream ends after its last frame. A file in a container ends before the
// start of the next picture.
type jpegXL struct {
	header      *jpegxl.Header
	isContainer bool
	collector   jpegxl.Collector
	skip        int // The size of the boxes that the parser examined.
	position    int // The position in the codestream, in bits.
	hasNoICC    bool
	end         int // The end of the picture. Zero if it is not known, and -1 if the parser cannot find it.
}

// findEnd implements [finder].
func (j *jpegXL) findEnd(in *input) int {
	data := in.Collected()
	if len(data) == 0 {
		if len(in.Carried()) > 0 {
			return avcodec.NotFound
		}
		data = in.data
	}
	if (!j.isContainer || j.position == 0) && j.end == 0 {
		end, err := j.examine(in, data)
		if err != nil {
			return avcodec.NotFound
		}
		if j.end = end; j.isContainer {
			j.skip += end
		}
	}
	if j.isContainer && j.end >= 0 {
		if err := j.skipBoxes(data); err != nil {
			if !errors.Is(err, jpegxl.ErrShort) {
				j.end = -1
			}
			return avcodec.NotFound
		}
		j.end = j.skip
	}
	if next := j.end - in.Buffered(); j.end >= 0 && next <= len(in.data) {
		return next
	}
	return avcodec.NotFound
}

// reset implements [resetter].
func (j *jpegXL) reset(*input, int) { *j = jpegXL{} }

// examine reads the header, and the headers of the frames if the codestream is not in a container.
//
// Parameters:
//   - in: gets the format of the picture.
//   - data: the bytes from the start of the picture.
//
// The result is the size of the picture, or of the first boxes in a container.
func (j *jpegXL) examine(in *input, data []byte) (int, error) {
	if j.skip > len(data) {
		return 0, jpegxl.ErrShort
	}
	stream, size := data[j.skip:], 0
	if j.isContainer || strings.HasPrefix(string(stream[:min(8, len(stream))]), jpegxl.Container) {
		var err error
		j.isContainer, j.collector.Most = true, 4096
		if size, err = j.collector.Collect(stream); err != nil {
			return 0, err
		}
		if stream = j.collector.Stream; len(stream) == 0 {
			j.skip += size
			return 0, jpegxl.ErrShort
		}
	}
	if j.position == 0 {
		h, err := jpegxl.Parse(stream, jpegxl.NoTests)
		if err != nil {
			return 0, err
		}
		j.header, j.position = h, h.Bits
		describeJPEGXL(in, h)
	}
	if j.isContainer {
		return size, nil
	}

	if !j.hasNoICC && j.header.HasICC {
		position, err := jpegxl.SkipICC(stream, j.position)
		if err != nil {
			return 0, err
		}
		j.hasNoICC, j.position = true, position
	}
	for {
		// The body of the frame before this one must be complete.
		if j.position >= 8*len(stream) {
			return 0, jpegxl.ErrShort
		}
		f, err := jpegxl.ParseFrame(stream, j.position, j.header)
		if err != nil {
			return 0, err
		}
		if j.position += int(f.Bits); f.IsLast {
			return j.position / 8, nil
		}
	}
}

// skipBoxes finds the start of the next picture after some boxes.
//
// Parameters:
//   - data: the bytes from the start of the picture.
func (j *jpegXL) skipBoxes(data []byte) error {
	big := binary.BigEndian
	for {
		if j.skip > len(data) {
			return jpegxl.ErrShort
		}
		rest := data[j.skip:]
		if start := string(rest[:min(8, len(rest))]); strings.HasPrefix(start, jpegxl.Codestream) || start == jpegxl.Container {
			return nil
		}
		if len(rest) < 8 {
			return jpegxl.ErrShort
		}
		size, headerSize := uint64(big.Uint32(rest)), uint64(8)
		if size == 1 {
			if len(rest) < 16 {
				return jpegxl.ErrShort
			}
			size, headerSize = big.Uint64(rest[8:]), 16
		}
		if size <= headerSize || size > uint64(math.MaxInt32-j.skip) {
			return avutil.ErrInvalidData
		}
		j.skip += int(size)
	}
}

// describeJPEGXL gives the stream the properties from the header.
//
// Parameters:
//   - in: gets the properties.
//   - h: the header.
func describeJPEGXL(in *input, h *jpegxl.Header) {
	in.parser.Width, in.parser.Height = h.Width, h.Height
	color := &in.stream.Color
	color.Space, color.Primaries, color.Transfer = avutil.SpaceUnspecified, avutil.PrimariesUnspecified, avutil.TransferUnspecified
	if h.Space == jpegxl.SpaceRGB || h.Space == jpegxl.SpaceXYB {
		color.Space = avutil.SpaceRGB
	}
	switch {
	case h.White == jpegxl.WhiteD65 && h.Primaries == jpegxl.PrimariesSRGB:
		color.Primaries = avutil.PrimariesBT709
	case h.White == jpegxl.WhiteD65 && h.Primaries == jpegxl.PrimariesP3:
		color.Primaries = avutil.PrimariesSMPTE432
	case h.White == jpegxl.WhiteD65 && h.Primaries == jpegxl.Primaries2100:
		color.Primaries = avutil.PrimariesBT2020
	case h.White == jpegxl.WhiteDCI && h.Primaries == jpegxl.PrimariesP3:
		color.Primaries = avutil.PrimariesSMPTE431
	}
	// The gamma values have a small tolerance.
	if near := func(value int) bool { return h.Transfer > value-100 && h.Transfer < value+100 }; near(45455) {
		color.Transfer = avutil.TransferGamma22
	} else if near(35714) {
		color.Transfer = avutil.TransferGamma28
	}
	transfers := map[int]avutil.ColorTransfer{
		jpegxl.TransferBT709: avutil.TransferBT709, jpegxl.TransferLinear: avutil.TransferLinear,
		jpegxl.TransferSRGB: avutil.TransferIEC6196621, jpegxl.TransferPQ: avutil.TransferSMPTE2084,
		jpegxl.TransferDCI: avutil.TransferSMPTE428, jpegxl.TransferHLG: avutil.TransferAribStdB67,
	}
	if transfer, ok := transfers[h.Transfer&^jpegxl.NamedCurve]; ok && h.Transfer > jpegxl.NamedCurve {
		color.Transfer = transfer
	}

	// These are the formats without alpha and with it, for 8, 16 and 32 bits.
	formats := [3][2]avutil.PixelFormat{
		{avutil.PixelFormatRGB24, avutil.PixelFormatRGBA}, {avutil.PixelFormatRGB48LE, avutil.PixelFormatRGBA64LE},
		{avutil.PixelFormatRGBF32LE, avutil.PixelFormatRGBAF32LE},
	}
	if h.Space == jpegxl.SpaceGray {
		formats = [3][2]avutil.PixelFormat{
			{avutil.PixelFormatGRAY8, avutil.PixelFormatYA8}, {avutil.PixelFormatGRAY16LE, avutil.PixelFormatYA16LE},
			{avutil.PixelFormatGRAYF32LE, avutil.PixelNone},
		}
	}
	depth, alpha := 2, 0
	if h.BitDepth <= 8 {
		depth = 0
	} else if h.BitDepth <= 16 {
		depth = 1
	}
	if h.HasAlpha {
		alpha = 1
		if color.Alpha = avutil.AlphaStraight; h.Associated {
			color.Alpha = avutil.AlphaPremultiplied
		}
	}
	in.parser.Format = formats[depth][alpha]
}
