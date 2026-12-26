// QuickTime 8BPS, RPZA, SMC and RLE decoders
// Copyright (C) 2003 Roberto Togni
// Copyright (C) 2003 The FFmpeg project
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

// Ported to Go from libavcodec/8bps.c, libavcodec/rpza.c, libavcodec/smc.c and libavcodec/qtrle.c in FFmpeg 9.1.

// Package quicktime decodes the simple codecs of the first versions of QuickTime: Animation, Video, Graphics and Planar RGB.
package quicktime

import (
	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	picture.Register(avcodec.Descriptor{Name: "qtrle", LongName: "QuickTime Animation (RLE) video"}, openAnimation)
	picture.Register(avcodec.Descriptor{Name: "rpza", LongName: "QuickTime video (RPZA)"},
		func(stream *avcodec.Parameters, _ *avutil.Options) (picture.Reader, error) {
			return &video{newKept(stream, avutil.PixelFormatRGB555LE)}, nil
		})
	picture.Register(avcodec.Descriptor{Name: "smc", LongName: "QuickTime Graphics (SMC)"},
		func(stream *avcodec.Parameters, _ *avutil.Options) (picture.Reader, error) {
			return &graphics{Kept: newKept(stream, avutil.PixelFormatPAL8)}, nil
		})
	picture.Register(avcodec.Descriptor{Name: "8bps", LongName: "QuickTime 8BPS video"}, openPlanes)
}

// newKept returns the common part of a decoder that divides its pictures into blocks.
//
// Parameters:
//   - stream: the format of the stream.
//   - format: the pixel format.
func newKept(stream *avcodec.Parameters, format avutil.PixelFormat) picture.Kept {
	k := picture.NewKept(stream)
	k.Blocks, k.Stream.PixelFormat = true, format
	return k
}

// cursor is a position in a picture that has small blocks. The blocks go from left to right and from top to bottom.
type cursor struct {
	width, stride int // The sizes of a row in pixels.
	row, column   int // The index of the first pixel of the row, and the position in the row.
	left          int // The number of blocks from the position to the end of the picture.
}

// newCursor returns the position of the first block.
//
// Parameters:
//   - width, height: the size of the picture in pixels.
func newCursor(width, height int) cursor {
	const size = picture.BlockSize
	return cursor{width: width, left: (width + size - 1) / size * ((height + size - 1) / size)}
}

// at returns the index of the first pixel of the block.
func (c *cursor) at() int { return c.row + c.column }

// skip goes to a subsequent block.
//
// Parameters:
//   - n: the number of blocks, which is not more than the number of blocks that are left.
func (c *cursor) skip(n int) {
	for range n {
		if c.column += picture.BlockSize; c.column >= c.width {
			c.row, c.column = c.row+picture.BlockSize*c.stride, 0
		}
	}
	c.left -= n
}
