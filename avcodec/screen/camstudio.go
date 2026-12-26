// CamStudio decoder
// Copyright (c) 2006 Reimar Doeffinger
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

// Ported to Go from libavcodec/cscd.c in FFmpeg 9.1.

package screen

import (
	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/lzo"
)

// camStudio decodes the codec of the program CamStudio. A packet has a picture, or the difference between two pictures.
type camStudio struct {
	unpacker
	stride int    // The size of a row in the packet.
	data   []byte // The data without compression. A short packet does not change the end.
}

// openCamStudio makes the decoder of a stream.
//
// Parameters:
//   - stream: the format of the stream.
func openCamStudio(stream *avcodec.Parameters, _ *avutil.Options) (picture.Reader, error) {
	u, err := newUnpacker(stream, map[int]avutil.PixelFormat{
		16: avutil.PixelFormatRGB555LE, 24: avutil.PixelFormatBGR24, 32: avutil.PixelFormatBGR0,
	})
	if err != nil {
		return nil, err
	}
	stride := (stream.Width*u.pixelSize + 3) &^ 3
	return &camStudio{unpacker: u, stride: stride, data: make([]byte, stride*stream.Height)}, nil
}

// ReadPicture implements [picture.Reader].
func (c *camStudio) ReadPicture(packet *avcodec.Packet) (*avutil.Frame, error) {
	const headerSize = 2
	if len(packet.Data) < headerSize {
		return nil, picture.Invalid("size of the packet")
	}
	f, err := c.Previous()
	if err != nil {
		return nil, err
	}
	flags, src := packet.Data[0], packet.Data[headerSize:]
	if err := c.unpack(src, flags>>1&7); err != nil {
		return nil, err
	}
	isKey := flags&1 != 0
	setKind(f, isKey)
	for y := range f.Height {
		row, values := flippedRow(f, 0, y, f.Width*c.pixelSize), c.data[y*c.stride:]
		if isKey {
			copy(row, values)
		} else {
			addBytes(row, values)
		}
	}
	return c.Show()
}

// unpack removes the compression.
//
// Parameters:
//   - src: the packet without the header.
//   - method: the compression.
func (c *camStudio) unpack(src []byte, method byte) error {
	const methodLZO, methodZlib = 0, 1
	n := 0
	switch method {
	case methodLZO:
		data, err := lzo.Decode(src, len(c.data))
		if err != nil {
			return picture.Invalid(err.Error())
		}
		n = copy(c.data, data)
	case methodZlib:
		var err error
		if n, err = c.stream.Whole(c.data, src); err != nil {
			return picture.Invalid(err.Error())
		}
	default:
		return picture.Invalid("compression")
	}
	// Some versions of the program ignore the last columns if the width is not a multiple of four.
	if n != len(c.data) && n != c.Stream.Width&^3*c.pixelSize*c.Stream.Height {
		return picture.Invalid("size of the data")
	}
	return nil
}
