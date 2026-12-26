// Screenpresso decoder
// Copyright (C) 2015 Vittorio Giovara <vittorio.giovara@gmail.com>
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

// Ported to Go from libavcodec/screenpresso.c in FFmpeg 9.1.

package screen

import (
	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// screenpresso decodes the codec of the program Screenpresso. A packet has a picture, or the difference between two pictures.
type screenpresso struct {
	unpacker
	data []byte
}

// openScreenpresso makes the decoder of a stream.
//
// Parameters:
//   - stream: the format of the stream.
func openScreenpresso(stream *avcodec.Parameters, _ *avutil.Options) (picture.Reader, error) {
	if err := avutil.CheckImageSize(stream.Width, stream.Height); err != nil {
		return nil, err
	}
	u, err := newUnpacker(stream, nil)
	return &screenpresso{unpacker: u, data: make([]byte, stream.Width*stream.Height*4)}, err
}

// ReadPicture implements [picture.Reader].
func (s *screenpresso) ReadPicture(packet *avcodec.Packet) (*avutil.Frame, error) {
	const headerSize = 2
	if len(packet.Data) <= headerSize {
		return nil, picture.Invalid("size of the packet")
	}
	isKey := packet.Data[0]&1 != 0
	size := int(packet.Data[1]>>2&3) + 1
	switch size {
	case 2:
		s.Stream.PixelFormat = avutil.PixelFormatRGB555LE
	case 3:
		s.Stream.PixelFormat = avutil.PixelFormatBGR24
	case 4:
		s.Stream.PixelFormat = avutil.PixelFormatBGR0
	default:
		return nil, picture.Invalid("size of a pixel")
	}
	stride := (s.Stream.Width*size + 3) &^ 3
	n, err := s.stream.Whole(s.data, packet.Data[headerSize:])
	if err != nil {
		return nil, err
	}
	if n < stride*s.Stream.Height {
		return nil, picture.Invalid("size of the data")
	}
	f, err := s.Previous()
	if err != nil {
		return nil, err
	}
	setKind(f, isKey)
	for y := range f.Height {
		row, values := flippedRow(f, 0, y, f.Width*size), s.data[y*stride:]
		if isKey {
			copy(row, values)
		} else {
			addBytes(row, values)
		}
	}
	return s.Show()
}
